// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

// Package docker defines a proxy for the Docker API.
//
// Summary: Change the internal container state transparently while providing
// an otherwise unmodified view from the external API.
//
// patch for:
//   - /start
//   - /restart
//   - /unpause
//
// unpatch for:
//
//   - /export
//   - /commit
//   - /changes  // TODO: Unimplemented
//   - /archive  // TODO: Unimplemented
//
// ignore:
//
//   - RestartPolicy -> no need to re-patch UNLESS if fail+restart during unpatch
//   - /exec/start -> no need to re-patch since container must already be started
package docker

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	iofs "io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	re "regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/oss-rebuild/internal/proxy/dockerfs"
	"github.com/google/oss-rebuild/pkg/proxy/cert"
	"github.com/pkg/errors"
)

const (
	// Path at which the proxy cert is created in the container execution
	// environment.
	// NOTE: /var/cache is chosen since it exists by default on almost every
	// distro and since it, by its semantics, can be emptied without having a
	// functional impact on running applications.
	ProxyCertPath    = "/var/cache/proxy.crt"
	ProxyCertJKSPath = "/var/cache/proxy.crt.jks"
	// Official interface for providing additional args to JVMs.
	javaTruststoreEnvVar = "JAVA_TOOL_OPTIONS"
	// Bazel configuration file that is interpreted first.
	// https://bazel.build/run/bazelrc#bazelrc-file-locations
	bazelSystemRCPath = "/etc/bazel.bazelrc"
	// Env var to which docker requests will be sent by the docker CLI.
	dockerEnvVar = "DOCKER_HOST"
	// The path to the docker proxy that can be bound within a container to make docker calls.
	proxySocketPath = "/var/cache/proxy.sock"
)

func readChunks(r io.Reader) chan []byte {
	c := make(chan []byte, 2)
	go func() {
		b := make([]byte, 1024)
		for {
			n, err := r.Read(b)
			if n > 0 {
				cpy := make([]byte, n)
				copy(cpy, b[:n])
				c <- cpy
			}
			if err != nil {
				c <- nil
				break
			}
		}
	}()
	return c
}

type containerNotFoundError struct{ string }

func (e containerNotFoundError) Error() string {
	return "No such container: " + e.string
}

type containerInfo struct {
	ID     string
	Mounts []struct {
		Destination string `json:"Destination"`
		Type        string `json:"Type"`
	} `json:"Mounts"`
	HostConfig struct {
		Binds []string `json:"Binds"`
	} `json:"HostConfig"`
}

func (info *containerInfo) HasMountFor(targetPath string) bool {
	cleanTarget := filepath.Clean(targetPath)
	for _, m := range info.Mounts {
		dest := filepath.Clean(m.Destination)
		if dest == cleanTarget || strings.HasPrefix(cleanTarget, dest+string(filepath.Separator)) {
			return true
		}
	}
	for _, b := range info.HostConfig.Binds {
		parts := strings.Split(b, ":")
		if len(parts) >= 2 {
			dest := filepath.Clean(parts[1])
			if dest == cleanTarget || strings.HasPrefix(cleanTarget, dest+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}

func inspectContainer(c *UDSHTTPClient, id string) (*containerInfo, error) {
	log.Printf("Inspecting container ID: %s", id)
	resp, err := c.Get("/containers/" + id + "/json")
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusNotFound:
		return nil, containerNotFoundError{id}
	case http.StatusInternalServerError:
		log.Printf("Failed to resolve ID for %s: %s", id, err)
		return nil, errors.New("Internal server error")
	default:
		defer resp.Body.Close()
		info := containerInfo{}
		d := json.NewDecoder(resp.Body)
		if err := d.Decode(&info); err != nil {
			return nil, errors.New("Failed to parse container")
		}
		return &info, nil
	}
}

func resolveContainerID(c *UDSHTTPClient, id string) (string, error) {
	info, err := inspectContainer(c, id)
	if err != nil {
		return "", err
	}
	return info.ID, nil
}

func truststoreCertPatch(fs dockerfs.Filesystem, cert []byte) (*patch, error) {
	truststore, err := locateTruststore(&fs)
	if err != nil {
		return nil, errors.Wrap(err, "locating truststore")
	}
	old := *truststore
	truststore.Contents = append(truststore.Contents[:], cert...)
	return newPatch(&old, truststore)
}

func createFile(fs dockerfs.Filesystem, content []byte, path string) error {
	if _, err := fs.Stat(path); err == nil {
		return iofs.ErrExist
	} else if !errors.Is(err, iofs.ErrNotExist) {
		return errors.Wrap(err, "checking for existing file")
	}
	name := filepath.Base(path)
	hdr, err := tar.FileInfoHeader(dockerfs.NewFileInfo(name, int64(len(content)), os.FileMode(0664), time.Now(), ""), "")
	if err != nil {
		return errors.Wrap(err, "constructing file header")
	}
	return fs.WriteFile(&dockerfs.File{Path: path, Metadata: *hdr, Contents: content})
}

func ensureHostConfig(img map[string]any, imageSpec []byte) (map[string]any, error) {
	if img == nil {
		return nil, errors.Errorf("unexpected null imageSpec\nBody: %s", string(imageSpec))
	}
	switch hostConfig := img["HostConfig"].(type) {
	case map[string]any:
		return hostConfig, nil
	case nil:
		m := make(map[string]any)
		img["HostConfig"] = m
		return m, nil
	default:
		return nil, errors.Errorf("unexpected type of HostConfig\nBody: %s", string(imageSpec))
	}
}

func getImageName(imageSpec []byte) string {
	img := make(map[string]any)
	if err := json.Unmarshal(imageSpec, &img); err != nil {
		return ""
	}
	if name, ok := img["Image"].(string); ok {
		return name
	}
	return ""
}

func (d *ContainerTruststorePatcher) populateProxyVolume(serverClient *UDSHTTPClient, volName, imageName string, certBytes, jksBytes []byte) error {
	log.Printf("Pre-populating proxy volume %s using image %s", volName, imageName)
	if imageName == "" {
		imageName = "alpine:latest"
	}
	createReq := map[string]any{
		"Image":      imageName,
		"Entrypoint": []string{"/bin/sh", "-c", "sleep 10"},
		"HostConfig": map[string]any{
			"Binds": []string{fmt.Sprintf("%s:/var/cache:rw", volName)},
		},
	}
	bodyBytes, err := json.Marshal(createReq)
	if err != nil {
		return err
	}
	resp, err := serverClient.Post("/containers/create", "application/json", bytes.NewReader(bodyBytes))
	if err != nil {
		log.Printf("Failed to create helper container for volume %s: %v", volName, err)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		log.Printf("Helper container creation returned HTTP %d for volume %s", resp.StatusCode, volName)
		return errors.Errorf("HTTP %d", resp.StatusCode)
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil || created.ID == "" {
		log.Printf("Failed to decode helper container ID for volume %s: %v", volName, err)
		return err
	}
	helperID := created.ID
	defer func() {
		req, _ := http.NewRequest("DELETE", fmt.Sprintf("/containers/%s?v=1&force=1", helperID), nil)
		delResp, err := serverClient.Do(req)
		if err == nil && delResp != nil {
			delResp.Body.Close()
		}
	}()

	startResp, err := serverClient.Post(fmt.Sprintf("/containers/%s/start", helperID), "application/json", nil)
	if err != nil {
		log.Printf("Failed to start helper container %s: %v", helperID, err)
		return err
	}
	startResp.Body.Close()

	dfs := dockerfs.Filesystem{Client: serverClient, Container: helperID}
	if err := createFile(dfs, certBytes, ProxyCertPath); err != nil {
		log.Printf("Error pre-populating proxy cert in volume %s: %v", volName, err)
	} else {
		log.Printf("Successfully pre-populated proxy cert in volume %s", volName)
	}
	if len(jksBytes) > 0 {
		_ = createFile(dfs, jksBytes, ProxyCertJKSPath)
	}

	stopResp, err := serverClient.Post(fmt.Sprintf("/containers/%s/stop", helperID), "application/json", nil)
	if err == nil && stopResp != nil {
		stopResp.Body.Close()
	}
	return nil
}

func addBinding(imageSpec []byte, from, to, mode string) (newSpec []byte, err error) {
	img := make(map[string]any)
	if err = json.Unmarshal(imageSpec, &img); err != nil {
		return nil, errors.Errorf("failed to unmarshal json: %s\nBody: %s", err, string(imageSpec))
	}
	hostConfig, err := ensureHostConfig(img, imageSpec)
	if err != nil {
		return nil, err
	}
	newBinding := strings.Join([]string{from, to, mode}, ":")
	bindsObj, ok := hostConfig["Binds"]
	if !ok || bindsObj == nil {
		hostConfig["Binds"] = []any{newBinding}
	} else {
		binds, ok := bindsObj.([]any)
		if !ok {
			return nil, errors.Errorf("unexpected type of HostConfig.Binds\nBody: %s", string(imageSpec))
		}
		hostConfig["Binds"] = append(binds, newBinding)
	}
	newSpec, err = json.Marshal(img)
	if err != nil {
		return nil, errors.Errorf("failed to re-marshal json: %s\nStruct: %s", err, img)
	}
	return newSpec, nil
}

func getNetwork(imageSpec []byte) (network string, err error) {
	img := make(map[string]any)
	if err = json.Unmarshal(imageSpec, &img); err != nil {
		return "", errors.Errorf("failed to unmarshal json: %s\nBody: %s", err, string(imageSpec))
	}
	if img["HostConfig"] == nil {
		return "", errors.Wrap(iofs.ErrNotExist, "reading HostConfig")
	}
	hostConfig, ok := img["HostConfig"].(map[string]any)
	if !ok {
		return "", errors.Errorf("unexpected type of HostConfig\nBody: %s", string(imageSpec))
	}
	if hostConfig["NetworkMode"] == nil {
		return "", errors.Wrap(iofs.ErrNotExist, "reading NetworkMode")
	}
	network, ok = hostConfig["NetworkMode"].(string)
	if !ok {
		return "", errors.Errorf("unexpected type of HostConfig.NetworkMode\nBody: %s", string(imageSpec))
	}
	return network, nil
}

func setNetwork(imageSpec []byte, network string) (newSpec []byte, err error) {
	img := make(map[string]any)
	if err = json.Unmarshal(imageSpec, &img); err != nil {
		return nil, errors.Errorf("failed to unmarshal json: %s\nBody: %s", err, string(imageSpec))
	}
	hostConfig, err := ensureHostConfig(img, imageSpec)
	if err != nil {
		return nil, err
	}
	hostConfig["NetworkMode"] = network
	// NOTE: Docker 29 clients populate NetworkingConfig.EndpointsConfig even
	// when --network is omitted, which conflicts with an overridden
	// HostConfig.NetworkMode.
	switch netCfg := img["NetworkingConfig"].(type) {
	case map[string]any:
		delete(netCfg, "EndpointsConfig")
	case nil:
	default:
		return nil, errors.Errorf("unexpected type of NetworkingConfig\nBody: %s", string(imageSpec))
	}
	newSpec, err = json.Marshal(img)
	if err != nil {
		return nil, errors.Errorf("failed to re-marshal json: %s\nStruct: %s", err, img)
	}
	return newSpec, nil
}

func getEnvVar(imageSpec []byte, avar string) (val string, err error) {
	img := make(map[string]any)
	if err = json.Unmarshal(imageSpec, &img); err != nil {
		return "", errors.Errorf("failed to unmarshal json: %s\nBody: %s", err, string(imageSpec))
	}
	raw, ok := img["Env"]
	var envs []any
	if ok && raw != nil {
		envs, ok = img["Env"].([]any)
		if !ok {
			return "", errors.Errorf("unexpected type of Env\nBody: %s", string(imageSpec))
		}
	}
	// NOTE: Last one wins!
	var found bool
	for _, env := range envs {
		if e, ok := env.(string); ok && strings.HasPrefix(e, avar+"=") {
			val = strings.TrimPrefix(e, avar+"=")
			found = true
		}
	}
	if !found {
		return "", iofs.ErrNotExist
	}
	return val, nil
}

func addEnvVars(imageSpec []byte, newVars []string) (newSpec []byte, err error) {
	img := make(map[string]any)
	if err = json.Unmarshal(imageSpec, &img); err != nil {
		return nil, errors.Errorf("failed to unmarshal json: %s\nBody: %s", err, string(imageSpec))
	}
	raw, ok := img["Env"]
	var envs []any
	if ok && raw != nil {
		envs, ok = img["Env"].([]any)
		if !ok {
			return nil, errors.Errorf("unexpected type of Env\nBody: %s", string(imageSpec))
		}
	}
	var patched []any
	for _, newVar := range newVars {
		patched = append(patched, newVar)
	}
	envs = append(envs, patched...)
	img["Env"] = envs
	newSpec, err = json.Marshal(img)
	if err != nil {
		return nil, errors.Errorf("failed to re-marshal json: %s\nStruct: %s", err, img)
	}
	return newSpec, nil
}

func removeEnvVars(imageSpec []byte, varNames []string) (newSpec []byte, err error) {
	img := make(map[string]any)
	if err = json.Unmarshal(imageSpec, &img); err != nil {
		return nil, errors.Errorf("failed to unmarshal json: %s\nBody: %s", err, string(imageSpec))
	}
	raw, ok := img["Env"]
	if !ok || raw == nil {
		return imageSpec, nil
	}
	envs, ok := img["Env"].([]any)
	if !ok {
		return nil, errors.Errorf("unexpected type of Env\nBody: %s", string(imageSpec))
	}
	stripped := make([]string, 0)
	for i := range envs {
		env, ok := envs[len(envs)-i-1].(string)
		if !ok {
			return nil, errors.Errorf("unexpected type of Env #%d\nBody: %s", i, string(imageSpec))
		}
		var j int
		var varName string
		for j, varName = range varNames {
			if env == varName || strings.HasPrefix(env, varName+"=") {
				goto skip
			}
		}
		stripped = append(stripped, env)
		continue
	skip:
		varNames[j] = varNames[len(varNames)-1]
		varNames = varNames[:len(varNames)-1]
	}
	// Reverse list.
	for i := range stripped[:(len(stripped)+1)/2] {
		stripped[i], stripped[len(stripped)-i-1] = stripped[len(stripped)-i-1], stripped[i]
	}
	img["Env"] = stripped
	newSpec, err = json.Marshal(img)
	if err != nil {
		return nil, errors.Errorf("failed to re-marshal json: %s\nStruct: %s", err, img)
	}
	return newSpec, nil
}

func trimQuotes(in string) string {
	for len(in) > 1 && in[0] == in[len(in)-1] && (in[0] == '\'' || in[0] == '"') {
		in = in[1 : len(in)-1]
	}
	return in
}

type actionType int

const (
	noAction actionType = iota
	patchEnvVarsDuring
	patchTruststoreBefore
	unpatchTruststoreDuring
	unpatchTruststoreAndEnvVarsDuring
)

var (
	containerCreatePattern  = re.MustCompile(`^(/v[^/]+)?/containers/create$`)
	containerStartPattern   = re.MustCompile(`^(/v[^/]+)?/containers/([^/]+)/start$`)
	containerExportPattern  = re.MustCompile(`^(/v[^/]+)?/containers/([^/]+)/export$`)
	containerRestartPattern = re.MustCompile(`^(/v[^/]+)?/containers/([^/]+)/restart$`)
	containerUnpausePattern = re.MustCompile(`^(/v[^/]+)?/containers/([^/]+)/unpause$`)
	commitPattern           = re.MustCompile(`^(/v[^/]+)?/commit$`)
)

// getActionType determines the actionType that should be taken along with the container ID on which the action should be taken.
func getActionType(req *http.Request) (actionType, string) {
	path := req.URL.Path
	switch {
	case containerCreatePattern.MatchString(path): // URI: /containers/create
		return patchEnvVarsDuring, ""
	case containerStartPattern.MatchString(path): // URI: /containers/<id>/start
		return patchTruststoreBefore, containerStartPattern.FindStringSubmatch(path)[2]
	case containerRestartPattern.MatchString(path): // URI: /containers/<id>/restart
		return patchTruststoreBefore, containerRestartPattern.FindStringSubmatch(path)[2]
	case containerUnpausePattern.MatchString(path): // URI: /containers/<id>/unpause
		return patchTruststoreBefore, containerUnpausePattern.FindStringSubmatch(path)[2]
	case containerExportPattern.MatchString(path): // URI: /containers/<id>/export
		return unpatchTruststoreDuring, containerExportPattern.FindStringSubmatch(path)[2]
	case commitPattern.MatchString(path): // URI: /commit?container=<id>
		return unpatchTruststoreAndEnvVarsDuring, req.URL.Query().Get("container")
	default:
		return noAction, ""
	}
}

var (
	httpInternalServerErrorResponse = []byte("HTTP/1.1 500 Internal Server Error\r\n\r\n")
	httpNotFoundResponse            = []byte("HTTP/1.1 404 Not Found\r\n\r\n")
	nullJSONBody                    = []byte("null\n")
)

type patch struct {
	Before *dockerfs.File
	After  *dockerfs.File
}

func newPatch(before, after *dockerfs.File) (*patch, error) {
	switch {
	case before == nil:
		// TODO: Implement file add.
		return nil, errors.New("file addition is unsupported")
	case after == nil:
		// TODO: Implement file delete.
		return nil, errors.New("file deletion is unsupported")
	case before.Metadata.Typeflag != after.Metadata.Typeflag:
		return nil, errors.New("file type modification is unsupported")
	}
	p := patch{before, after}
	if !filepath.IsAbs(*p.Path()) {
		return nil, errors.New("patched path must be absolute")
	}
	return &p, nil
}

// Apply writes the After file to the target container.
func (p patch) Apply(fs *dockerfs.Filesystem) error {
	return fs.WriteFile(p.After)
}

// Revert writes the Before file to the target container, validating After is the current state.
func (p patch) Revert(fs *dockerfs.Filesystem) error {
	f, err := fs.Open(*p.Path())
	if err != nil {
		return err
	}
	// TODO: Either remove and support smart rollback or make check more robust.
	if !bytes.Equal(f.Contents, p.After.Contents) {
		return errors.New("out of band change to patched file: " + *p.Path())
	}
	if err := fs.WriteFile(p.Before); err != nil {
		return err
	}
	return nil
}

// Path returns the file path associated with patch.
func (p patch) Path() *string {
	if p.Before == nil {
		return &p.After.Path
	}
	return &p.Before.Path
}

type patchSet struct {
	*sync.Mutex
	Patches []patch
}

type FileWriteMode int

const (
	OverwriteExisting FileWriteMode = iota
	AppendToExisting
	ErrorOnExisting
)

type CustomFile struct {
	Content []byte
	Mode    FileWriteMode
}

// ContainerTruststorePatcher provides a Docker API proxy that patches the container truststore while running.
type ContainerTruststorePatcher struct {
	cert                 x509.Certificate
	envVars              []string
	truststoreEnvVars    []string
	javaTruststoreEnvVar bool
	bazelTruststore      bool
	customFiles          map[string]CustomFile
	networkOverride      string // TODO: Not a good fit for this abstraction
	proxySocket          string
	patchMap             map[string]*patchSet
	m                    sync.Mutex
	created              atomic.Uint32
}

// ContainerTruststorePatcherOpts defines the optional parameters for creating a ContainerTruststorePatcher.
type ContainerTruststorePatcherOpts struct {
	EnvVars              []string
	TruststoreEnvVars    []string
	JavaTruststoreEnvVar bool
	BazelTruststore      bool
	CustomFiles          map[string]CustomFile
	RecursiveProxy       bool
	NetworkOverride      string
}

// NewContainerTruststorePatcher creates a new ContainerTruststorePatcher with the provided certificate and options.
func NewContainerTruststorePatcher(cert x509.Certificate, opts ContainerTruststorePatcherOpts) (*ContainerTruststorePatcher, error) {
	var sockName string
	if opts.RecursiveProxy {
		file, err := os.CreateTemp("/tmp", "proxy-*.sock")
		if err != nil {
			return nil, errors.Wrap(err, "creating temporary socket")
		}
		sockName = file.Name()
		if err := os.Remove(file.Name()); err != nil {
			return nil, errors.Wrap(err, "cleaning up temporary socket")
		}
	}

	return &ContainerTruststorePatcher{
		cert:                 cert,
		envVars:              opts.EnvVars,
		truststoreEnvVars:    opts.TruststoreEnvVars,
		javaTruststoreEnvVar: opts.JavaTruststoreEnvVar,
		bazelTruststore:      opts.BazelTruststore,
		customFiles:          opts.CustomFiles,
		networkOverride:      opts.NetworkOverride,
		proxySocket:          sockName,
		patchMap:             make(map[string]*patchSet),
	}, nil
}

// leasePatchSet locks and returns the provided container's patchSet.
// NOTE: The patchSet is returned locked and it is the responsibility of the
// caller to unlock it when complete.
func (d *ContainerTruststorePatcher) leasePatchSet(container string) *patchSet {
	d.m.Lock()
	defer d.m.Unlock()
	p, ok := d.patchMap[container]
	if !ok {
		p = new(patchSet)
		p.Mutex = new(sync.Mutex)
		d.patchMap[container] = p
	}
	p.Lock()
	return p
}

// Proxy serves the Docker API while patching the container truststore.
func (d *ContainerTruststorePatcher) Proxy(srvAddr, dockerAddr string) {
	proxyChan := make(chan net.Conn, 1)
	udsChan := make(chan net.Conn, 1)

	network := "tcp"
	address := srvAddr
	if strings.HasPrefix(address, "unix://") {
		network = "unix"
		address = strings.TrimPrefix(address, "unix://")
		if err := os.Remove(address); err != nil && !errors.Is(err, iofs.ErrNotExist) {
			log.Fatal(err)
		}
	} else if strings.HasPrefix(address, "tcp://") {
		address = strings.TrimPrefix(address, "tcp://")
	}
	tl, err := net.Listen(network, address)
	if err != nil {
		log.Fatal(err)
	}
	if network == "unix" {
		if err := os.Chmod(address, 0660); err != nil {
			log.Fatal(err)
		}
	}
	go func() {
		for {
			c, err := tl.Accept()
			if err != nil {
				log.Printf("Failed to establish connection: %s", err)
				continue
			}
			proxyChan <- c
		}
	}()
	if d.proxySocket != "" {
		ul, err := net.Listen("unix", d.proxySocket)
		if err != nil {
			log.Fatal(err)
		}
		if err := os.Chmod(ul.Addr().String(), 0660); err != nil {
			log.Fatal(err)
		}
		go func() {
			for {
				c, err := ul.Accept()
				if err != nil {
					log.Printf("Failed to establish connection: %s", err)
					continue
				}
				udsChan <- c
			}
		}()
	}
	for {
		var c net.Conn
		select {
		case c = <-proxyChan:
		case c = <-udsChan:
		}
		s, err := net.Dial("unix", dockerAddr)
		if err != nil {
			log.Printf("Failed to establish connection: %s", err)
			continue
		}
		go d.proxyRequest(c, s)
	}
}

func (d *ContainerTruststorePatcher) proxyRequest(clientConn, serverConn net.Conn) {
	defer clientConn.Close()
	defer serverConn.Close()
	// Read request from client.
	req, err := http.ReadRequest(bufio.NewReader(clientConn))
	if err != nil {
		log.Printf("Failed to read client request from %s: %s", clientConn.RemoteAddr(), err)
		return
	}
	log.Printf("Proxying request: %s %s", req.Method, req.URL.RequestURI())
	serverClient := NewUDSHTTPClient(serverConn.RemoteAddr().String())
	action, id := getActionType(req)
	var createdVolName, createdImageName string
	switch action {
	case patchEnvVarsDuring:
		body, err := io.ReadAll(req.Body)
		if err != nil {
			log.Fatalf("Failed to read body for request %s: %s", req.URL.Path, err)
		}
		newBody := body
		// NOTE: This binding overlaps with the cert file we write at start time.
		// Due to Docker's fs layering behavior, this allows us to ensure export
		// and commit operations on the container won't pick up any new files or
		// directories written to the dir during its execution.
		volName := fmt.Sprintf("proxy-vol%d", d.created.Add(1))
		createdVolName = volName
		createdImageName = getImageName(body)
		newBody, err = addBinding(newBody, volName, filepath.Dir(ProxyCertPath), "rw")
		if err != nil {
			log.Fatalf("Failed to add volume for request %s: %s", req.URL.Path, err)
		}
		var vars []string
		for _, v := range d.envVars {
			vars = append(vars, v)
		}
		for _, v := range d.truststoreEnvVars {
			vars = append(vars, v+"="+ProxyCertPath)
		}
		if d.javaTruststoreEnvVar {
			// NOTE: Since other user-provided values can be set in JAVA_TOOL_OPTIONS,
			// we merge the proxy-specific arg into the existing value, if present.
			val, err := getEnvVar(newBody, javaTruststoreEnvVar)
			if err != nil && !errors.Is(err, iofs.ErrNotExist) {
				log.Fatalf("Failed to get env var for request %s: %s", req.URL.Path, err)
			}
			newVal := val
			if val != "" {
				newVal = trimQuotes(val) + " "
			}
			newVal += "-Djavax.net.ssl.trustStore=" + ProxyCertJKSPath
			vars = append(vars, javaTruststoreEnvVar+"="+newVal)
			log.Printf("Updated %s [old=%s, new=%s]", javaTruststoreEnvVar, val, newVal)
		}
		if d.proxySocket != "" {
			newBody, err = addBinding(newBody, d.proxySocket, proxySocketPath, "rw")
			if err != nil {
				log.Fatalf("failed to add docker bindings for request %s: %s", req.URL.Path, err)
			}
			vars = append(vars, dockerEnvVar+"=unix://"+proxySocketPath)
			log.Printf("Bound %s to %s", d.proxySocket, proxySocketPath)
		}
		newBody, err = addEnvVars(newBody, vars)
		if err != nil {
			log.Fatalf("Failed to add env vars for request %s: %s", req.URL.Path, err)
		}
		if d.networkOverride != "" {
			network, err := getNetwork(newBody)
			if err != nil && !errors.Is(err, iofs.ErrNotExist) {
				log.Fatalf("Failed to get network for request %s: %s", req.URL.Path, err)
			}
			log.Printf("Modifying network from %s to %s", network, d.networkOverride)
			newBody, err = setNetwork(newBody, d.networkOverride)
			if err != nil {
				log.Fatalf("Failed to set network for request %s: %s", req.URL.Path, err)
			}
		}
		req.ContentLength = int64(len(newBody))
		req.Body = io.NopCloser(bytes.NewReader(newBody))
	case patchTruststoreBefore:
		info, err := inspectContainer(serverClient, id)
		if err != nil {
			log.Printf("Unable to inspect container: %s", err)
			switch err.(type) {
			case containerNotFoundError:
				clientConn.Write(httpNotFoundResponse)
			default:
				clientConn.Write(httpInternalServerErrorResponse)
			}
			return
		}
		id = info.ID
		dfs := dockerfs.Filesystem{Client: serverClient, Container: id}
		certBytes := cert.ToPEM(&d.cert)
		// NOTE: This doesn't need to be cleaned up due to the enclosing volume
		// binding made at creation time.
		if info.HasMountFor(ProxyCertPath) {
			log.Printf("Target path %s is inside a volume or bind mount, pre-populated at creation time", ProxyCertPath)
		} else {
			if err := createFile(dfs, certBytes, ProxyCertPath); err != nil {
				log.Printf("Creating pre-start proxy cert: %v", err)
				break
			}
			if d.javaTruststoreEnvVar {
				jks, err := cert.ToJKS(&d.cert)
				if err != nil {
					log.Printf("Generating java proxy cert: %v", err)
					break
				}
				if err := createFile(dfs, jks, ProxyCertJKSPath); err != nil {
					log.Printf("Creating java proxy cert: %v", err)
					break
				}
			}
		}
		if d.bazelTruststore {
			bazelRCContents := fmt.Sprintf("startup --host_jvm_args=-Djavax.net.ssl.trustStore=%s", ProxyCertJKSPath)
			bazelRCBytes := []byte(bazelRCContents)
			f, err := dfs.OpenAndResolve(bazelSystemRCPath)
			if err != nil {
				if errors.Is(err, iofs.ErrNotExist) {
					if err := createFile(dfs, bazelRCBytes, bazelSystemRCPath); err != nil {
						log.Printf("Creating bazelrc file: %v", err)
						break
					}
				} else {
					log.Printf("Reading bazelrc file: %v", err)
					break
				}
			} else {
				f.Contents = append(f.Contents[:], bazelRCBytes...)
				err = dfs.WriteFile(f)
				if err != nil {
					log.Printf("Writing to bazelrc file: %v", err)
					break
				}
			}
		}
		// TODO: Consider supporting templating in file content to allow dynamic insertion of cert paths.
		customFilesFailed := false
		for path, file := range d.customFiles {
			f, err := dfs.OpenAndResolve(path)
			if err != nil {
				if errors.Is(err, iofs.ErrNotExist) {
					if err := createFile(dfs, file.Content, path); err != nil {
						log.Printf("Creating custom file %s: %v", path, err)
						customFilesFailed = true
						break
					}
				} else {
					log.Printf("Reading custom file %s: %v", path, err)
					customFilesFailed = true
					break
				}
			} else {
				switch file.Mode {
				case OverwriteExisting:
					f.Contents = file.Content
					err = dfs.WriteFile(f)
				case AppendToExisting:
					f.Contents = append(f.Contents[:], file.Content...)
					err = dfs.WriteFile(f)
				case ErrorOnExisting:
					log.Printf("Custom file %s already exists", path)
					customFilesFailed = true
				}
				if customFilesFailed {
					break
				}
				if err != nil {
					log.Printf("Writing to custom file %s: %v", path, err)
					customFilesFailed = true
					break
				}
			}
		}
		if customFilesFailed {
			break
		}
		patchset := d.leasePatchSet(id)
		if len(patchset.Patches) > 0 {
			log.Printf("Active patches applied for %s", id)
			patchset.Unlock()
			break
		}
		truststorePatch, err := truststoreCertPatch(dfs, certBytes)
		if err != nil {
			log.Printf("patching certstore for %s: %v", id, err)
			patchset.Unlock()
			break
		}
		if err := truststorePatch.Apply(&dfs); err != nil {
			log.Printf("Unable to apply patch for %s: %v", id, err)
			patchset.Unlock()
			break
		}
		patchset.Patches = append(patchset.Patches, *truststorePatch)
		patchset.Unlock()
	case unpatchTruststoreAndEnvVarsDuring:
		body, err := io.ReadAll(req.Body)
		if err != nil {
			log.Fatalf("failed to read body for request %s: %v", req.URL.Path, err)
		}
		var otherVars []string
		if d.javaTruststoreEnvVar {
			otherVars = append(otherVars, javaTruststoreEnvVar)
		}
		if d.proxySocket != "" {
			otherVars = append(otherVars, dockerEnvVar)
		}
		allVars := append(otherVars, d.envVars...)
		allVars = append(otherVars, d.truststoreEnvVars...)
		var newBody []byte
		if len(body) > 0 && !bytes.Equal(body, nullJSONBody) {
			newBody, err = removeEnvVars(body, allVars)
			if err != nil {
				log.Fatalf("failed to remove env vars for request %s: %s", req.URL.Path, err)
			}
		} else {
			// With a null body, the docker daemon will access the container
			// specifications internally. As such, we need to substitute this out for
			// our own specification.
			origBody := body
			origID := id
			resp, err := serverClient.Get("/containers/" + id + "/json")
			if err != nil {
				log.Fatalf("failed to fetch container spec for %s: %s", id, err)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				log.Fatalf("failed to read body for request %s: %s", resp.Request.URL.Path, err)
			}
			resp.Body.Close()
			cnt := make(map[string]any)
			if err = json.Unmarshal(body, &cnt); err != nil {
				log.Fatalf("bad container spec for %s: %s", id, string(body))
			}
			cfg, err := json.Marshal(cnt["Config"])
			if err != nil {
				log.Fatalf("failed to marshal config for %s: %s\n%s", id, err, cnt["Config"])
			}
			newCfg, err := removeEnvVars(cfg, allVars)
			if err != nil {
				log.Fatalf("failed to remove env vars for request %s: %s", req.URL.Path, err)
			}
			resp, err = serverClient.Post("/commit?container="+origID, "application/json", bytes.NewReader(newCfg))
			if err != nil {
				log.Fatalf("failed to commit container for %s: %s\n%s", id, err, string(newCfg))
			}
			img := struct {
				ID string `json:"Id"`
			}{}
			d := json.NewDecoder(resp.Body)
			if err := d.Decode(&img); err != nil {
				log.Fatalf("failed to decode temporary container response for %s: %s", id, err)
			}
			resp.Body.Close()
			resp, err = serverClient.Post("/containers/create", "application/json", bytes.NewReader(append([]byte(`{"Image": "`+img.ID+`",`), newCfg[1:]...)))
			if err != nil {
				log.Fatalf("failed to create temporary container for %s: %s", id, err)
			}
			container := struct {
				ID string `json:"Id"`
			}{}
			d = json.NewDecoder(resp.Body)
			if err := d.Decode(&container); err != nil {
				log.Fatalf("failed to decode temporary container response for %s: %s", id, err)
			}
			resp.Body.Close()
			newID := container.ID
			req.URL.RawQuery = strings.Replace(req.URL.RawQuery, "container="+origID, "container="+newID, -1)
			newBody = origBody
		}
		if len(body) > 0 {
			req.ContentLength = int64(len(newBody))
			req.Body = io.NopCloser(bytes.NewReader(newBody))
		}
		fallthrough
	case unpatchTruststoreDuring:
		id, err = resolveContainerID(serverClient, id)
		if err != nil {
			log.Printf("Unable to resolve container ID: %s", err)
			switch err.(type) {
			case containerNotFoundError:
				clientConn.Write(httpNotFoundResponse)
			default:
				clientConn.Write(httpInternalServerErrorResponse)
			}
			return
		}
		dfs := dockerfs.Filesystem{Client: serverClient, Container: id}
		patchset := d.leasePatchSet(id)
		defer patchset.Unlock()
		if len(patchset.Patches) == 0 {
			break
		}
		// TODO: /pause the container here to ensure container operations don't see unpatched changes.
		for _, p := range patchset.Patches {
			if err := p.Revert(&dfs); err != nil {
				// XXX: This is a really bad situation. If we can't revert the
				// patches applied, it's better we crash and try to ensure the
				// corrupted state doesn't go silently unreported.
				log.Fatalf("Failed to revert patches for %s: %s", id, err)
			}
		}
		// Re-apply the patches once the command completes.
		defer func() {
			var applied []int
			for i, p := range patchset.Patches {
				if err := p.Apply(&dfs); err != nil {
					log.Printf("Failed to re-apply patches for %s: %s", id, err)
				} else {
					applied = append(applied, i)
				}
			}
			if len(applied) == 0 {
				patchset.Patches = patchset.Patches[:0]
			} else if len(applied) != len(patchset.Patches) {
				log.Printf("Attempting to recover from patch application failure for %s", id)
				for _, idx := range applied {
					p := patchset.Patches[idx]
					if err := p.Revert(&dfs); err != nil {
						// Rollback failed. We're in an inconsistent state so crashing
						// is the safest option.
						log.Fatalf("Failed to recover from repatch failure for %s: %s", id, err)
					}
				}
				patchset.Patches = patchset.Patches[:0]
			}
		}()
	}
	// Round-trip request to API server and complete request with client..
	// TODO: Use uds HTTPClient once Upgrade works.
	if err := req.Write(serverConn); err != nil {
		log.Printf("Failed to write client request: %s", err)
		clientConn.Write(httpInternalServerErrorResponse)
		return
	}
	// Use a buffered reader so that any bytes the server sends immediately
	// after the HTTP response (e.g. gRPC/HTTP2 frames after a 101 upgrade)
	// are not lost when we switch to raw byte proxying.
	serverBuf := bufio.NewReader(serverConn)
	resp, err := http.ReadResponse(serverBuf, req)
	if err != nil {
		log.Printf("Failed to read server response: %s", err)
		clientConn.Write(httpInternalServerErrorResponse)
		return
	}
	// PERF: Ideally we'd support keep-alive but unconditional closure avoids
	// needing to implement connection management and ensures the client doesn't
	// try to reuse the connection that we're closing.
	// TODO: Use http.Server to get connection management.
	resp.Header.Set("Connection", "close")
	if err := resp.Write(clientConn); err != nil {
		log.Printf("Failed to write server response: %s", err)
		return
	}
	if createdVolName != "" && resp.StatusCode == http.StatusCreated {
		certBytes := cert.ToPEM(&d.cert)
		var jksBytes []byte
		if d.javaTruststoreEnvVar {
			jksBytes, _ = cert.ToJKS(&d.cert)
		}
		if err := d.populateProxyVolume(serverClient, createdVolName, createdImageName, certBytes, jksBytes); err != nil {
			log.Printf("Failed pre-populating proxy volume %s: %v", createdVolName, err)
		}
	}
	if req.Header.Get("Upgrade") != "" && resp.StatusCode == http.StatusSwitchingProtocols {
		log.Printf("Upgraded protocol to %s", req.Header.Get("Upgrade"))
		// Transparently proxy bytes between client and server.
		// Server dictates termination.
		clientChunks := readChunks(clientConn)
		serverChunks := readChunks(serverBuf)
		for {
			select {
			case b := <-clientChunks:
				if b == nil {
					continue
				}
				serverConn.Write(b)
			case b := <-serverChunks:
				if b == nil {
					goto term
				}
				clientConn.Write(b)
			}
		}
	term:
	}
	log.Printf("Responding %d to request: %s %s", resp.StatusCode, req.Method, req.URL.RequestURI())
}
