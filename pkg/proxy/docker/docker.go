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
	"bytes"
	"context"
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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/google/oss-rebuild/internal/httpx"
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

type containerNotFoundError struct{ string }

func (e containerNotFoundError) Error() string {
	return "No such container: " + e.string
}

func resolveContainerID(c *httpx.BoundEndpointClient, id string) (string, error) {
	log.Printf("Resolving container ID: %s", id)
	resp, err := c.Get("/containers/" + id + "/json")
	if err != nil {
		return "", err
	}
	if resp.Body != nil {
		defer resp.Body.Close()
	}
	switch resp.StatusCode {
	case http.StatusNotFound:
		return "", containerNotFoundError{id}
	case http.StatusInternalServerError:
		log.Printf("Failed to resolve ID for %s: %s", id, resp.Status)
		return "", errors.New("Internal server error")
	default:
		container := struct {
			ID string `json:"Id"`
		}{}
		d := json.NewDecoder(resp.Body)
		if err := d.Decode(&container); err != nil {
			return "", errors.New("Failed to parse container")
		}
		return container.ID, nil
	}
}

func truststoreCertPatch(fs dockerfs.Filesystem, cert []byte) (*patch, error) {
	truststore, err := locateTruststore(&fs)
	if err != nil {
		return nil, errors.Wrap(err, "locating truststore")
	}
	old := *truststore
	truststore.Contents = slices.Concat(old.Contents, cert)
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

func trimQuotes(in string) string {
	for len(in) > 1 && in[0] == in[len(in)-1] && (in[0] == '\'' || in[0] == '"') {
		in = in[1 : len(in)-1]
	}
	return in
}

// Matches Moby's versionMatcher ("/v{version:[0-9.]+}").
// https://github.com/moby/moby/blob/v28.5.2/api/server/server.go#L23
var apiVersionPattern = re.MustCompile(`^v[0-9.]+$`)

type proxiedKey struct{}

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

func (d *ContainerTruststorePatcher) patchedEnvVars(spec []byte) ([]string, error) {
	var vars []string
	vars = append(vars, d.envVars...)
	for _, v := range d.truststoreEnvVars {
		vars = append(vars, v+"="+ProxyCertPath)
	}
	if d.javaTruststoreEnvVar {
		// NOTE: Since other user-provided values can be set in JAVA_TOOL_OPTIONS,
		// we merge the proxy-specific arg into the existing value, if present.
		val, err := getEnvVar(spec, javaTruststoreEnvVar)
		if err != nil && !errors.Is(err, iofs.ErrNotExist) {
			return nil, err
		}
		trustStoreFlag := "-Djavax.net.ssl.trustStore=" + ProxyCertJKSPath
		newVal := trimQuotes(val)
		if !strings.Contains(newVal, trustStoreFlag) {
			if newVal != "" {
				newVal += " "
			}
			newVal += trustStoreFlag
		}
		vars = append(vars, javaTruststoreEnvVar+"="+newVal)
		log.Printf("Updated %s [old=%s, new=%s]", javaTruststoreEnvVar, val, newVal)
	}
	if d.proxySocket != "" {
		vars = append(vars, dockerEnvVar+"=unix://"+proxySocketPath)
	}
	return vars, nil
}

func (d *ContainerTruststorePatcher) transformCreate(body []byte) ([]byte, error) {
	// Mount an anonymous volume over ProxyCertPath's parent directory so cert
	// files written at start time stay out of container exports and commits,
	// avoid collisions across proxy restarts, and are cleaned up on removal.
	newBody, err := addAnonymousVolume(body, filepath.Dir(ProxyCertPath))
	if err != nil {
		return nil, errors.Wrap(err, "adding volume")
	}
	if d.proxySocket != "" {
		newBody, err = addBinding(newBody, d.proxySocket, proxySocketPath, "rw")
		if err != nil {
			return nil, errors.Wrap(err, "adding docker bindings")
		}
		log.Printf("Bound %s to %s", d.proxySocket, proxySocketPath)
	}
	vars, err := d.patchedEnvVars(newBody)
	if err != nil {
		return nil, errors.Wrap(err, "getting env vars")
	}
	newBody, err = addEnvVars(newBody, vars)
	if err != nil {
		return nil, errors.Wrap(err, "adding env vars")
	}
	if d.networkOverride != "" {
		network, err := getNetwork(newBody)
		if err != nil && !errors.Is(err, iofs.ErrNotExist) {
			return nil, errors.Wrap(err, "getting network")
		}
		log.Printf("Modifying network from %s to %s", network, d.networkOverride)
		newBody, err = setNetwork(newBody, d.networkOverride)
		if err != nil {
			return nil, errors.Wrap(err, "setting network")
		}
	}
	return newBody, nil
}

func (d *ContainerTruststorePatcher) transformExec(body []byte) ([]byte, error) {
	vars, err := d.patchedEnvVars(body)
	if err != nil {
		return nil, errors.Wrap(err, "getting env vars")
	}
	return addEnvVars(body, vars)
}

func (d *ContainerTruststorePatcher) applyContainerPatches(dockerClient httpx.BasicClient, id string) {
	patchset := d.leasePatchSet(id)
	defer patchset.Unlock()
	if len(patchset.Patches) > 0 {
		log.Printf("Active patches applied for %s", id)
		return
	}
	dfs := dockerfs.Filesystem{Client: dockerClient, Container: id}
	succeeded := false
	defer func() {
		if !succeeded {
			for i := len(patchset.Patches) - 1; i >= 0; i-- {
				if err := patchset.Patches[i].Revert(&dfs); err != nil {
					log.Printf("Reverting partial patch for %s: %v", id, err)
				}
			}
			patchset.Patches = nil
		}
	}()
	certBytes := cert.ToPEM(&d.cert)
	// NOTE: This doesn't need to be cleaned up due to the enclosing volume
	// binding made at creation time.
	if err := createFile(dfs, certBytes, ProxyCertPath); err != nil {
		log.Printf("Creating proxy cert: %v", err)
		return
	}
	if d.javaTruststoreEnvVar {
		jks, err := cert.ToJKS(&d.cert)
		if err != nil {
			log.Printf("Generating java proxy cert: %v", err)
			return
		}
		if err := createFile(dfs, jks, ProxyCertJKSPath); err != nil {
			log.Printf("Creating java proxy cert: %v", err)
			return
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
					return
				}
			} else {
				log.Printf("Reading bazelrc file: %v", err)
				return
			}
		} else {
			old := *f
			f.Contents = slices.Concat(old.Contents, bazelRCBytes)
			p, err := newPatch(&old, f)
			if err != nil {
				log.Printf("Creating bazelrc patch: %v", err)
				return
			}
			if err := p.Apply(&dfs); err != nil {
				log.Printf("Writing to bazelrc file: %v", err)
				return
			}
			patchset.Patches = append(patchset.Patches, *p)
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
			old := *f
			switch file.Mode {
			case OverwriteExisting:
				f.Contents = file.Content
			case AppendToExisting:
				f.Contents = slices.Concat(old.Contents, file.Content)
			case ErrorOnExisting:
				log.Printf("Custom file %s already exists", path)
				customFilesFailed = true
			}
			if customFilesFailed {
				break
			}
			p, err := newPatch(&old, f)
			if err != nil {
				log.Printf("Creating custom file patch %s: %v", path, err)
				customFilesFailed = true
				break
			}
			if err := p.Apply(&dfs); err != nil {
				log.Printf("Writing to custom file %s: %v", path, err)
				customFilesFailed = true
				break
			}
			patchset.Patches = append(patchset.Patches, *p)
		}
	}
	if customFilesFailed {
		return
	}
	truststorePatch, err := truststoreCertPatch(dfs, certBytes)
	if err != nil {
		if errors.Is(err, iofs.ErrNotExist) || errors.Is(err, errUnsupportedDistro) {
			log.Printf("Skipping certstore patch for %s: %v", id, err)
			succeeded = true
		} else {
			log.Printf("Failed to patch certstore for %s: %v", id, err)
		}
		return
	}
	if err := truststorePatch.Apply(&dfs); err != nil {
		log.Printf("Unable to apply patch for %s: %v", id, err)
		return
	}
	patchset.Patches = append(patchset.Patches, *truststorePatch)
	succeeded = true
}

func repatchContainer(dfs *dockerfs.Filesystem, id string, patchset *patchSet) {
	var applied []int
	for i, p := range patchset.Patches {
		if err := p.Apply(dfs); err != nil {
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
			if err := p.Revert(dfs); err != nil {
				// Rollback failed. We're in an inconsistent state so crashing
				// is the safest option.
				log.Fatalf("Failed to recover from repatch failure for %s: %s", id, err)
			}
		}
		patchset.Patches = patchset.Patches[:0]
	}
}

// NewProxyServer constructs a goproxy.ProxyHttpServer configured to proxy and
// patch Docker Engine API requests destined for dockerHost.
func (d *ContainerTruststorePatcher) NewProxyServer(dockerHost string) (*goproxy.ProxyHttpServer, error) {
	transport, err := httpx.NewBoundEndpointTransport(dockerHost)
	if err != nil {
		return nil, err
	}
	// Avoid HTTP/2, automatic gzip mutation, or proxy env vars when talking to the Docker daemon.
	transport.Proxy = nil
	transport.ForceAttemptHTTP2 = false
	transport.DisableCompression = true
	dockerClient := httpx.NewBoundEndpointClient(transport)

	p := goproxy.NewProxyHttpServer()
	p.Tr = transport.Transport
	p.KeepAcceptEncoding = true
	p.OnRequest().HandleConnect(goproxy.AlwaysReject)
	p.OnRequest().DoFunc(func(r *http.Request, _ *goproxy.ProxyCtx) (*http.Request, *http.Response) {
		if r.Context().Value(proxiedKey{}) == nil {
			resp := goproxy.NewResponse(r, goproxy.ContentTypeText, http.StatusBadRequest, "")
			resp.Header.Del("Content-Type")
			resp.Header.Set("Content-Length", "0")
			return r, resp
		}
		return r, nil
	})

	forward := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), proxiedKey{}, true))
		r.URL = transport.ResolveURL(r.URL)
		r.Host = r.URL.Host
		p.ServeHTTP(w, r)
	})
	mux := http.NewServeMux()
	mux.Handle("/", forward)
	handleDocker := func(method, pattern string, h http.Handler) {
		mux.Handle(method+" "+pattern, h)
		mux.Handle(method+" /{version}"+pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if apiVersionPattern.MatchString(r.PathValue("version")) {
				h.ServeHTTP(w, r)
				return
			}
			forward.ServeHTTP(w, r)
		}))
	}
	handleDocker(http.MethodPost, "/containers/create", transformBody(d.transformCreate, forward))
	handleDocker(http.MethodPost, "/containers/{id}/exec", transformBody(d.transformExec, forward))
	for _, action := range []string{"start", "restart", "unpause"} {
		handleDocker(http.MethodPost, "/containers/{id}/"+action, d.patchBeforeStart(dockerClient, forward))
	}
	handleDocker(http.MethodGet, "/containers/{id}/export", d.unpatchBeforeExport(dockerClient, forward))
	handleDocker(http.MethodPost, "/commit", d.unpatchBeforeCommit(dockerClient, forward))

	p.NonproxyHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("Proxying request: %s %s", r.Method, r.URL.RequestURI())
		// Match Moby's gorilla/mux router, which routes on decoded URL.Path.
		// https://github.com/moby/moby/blob/v28.5.2/api/server/server.go#L87
		r.URL.RawPath = ""
		mux.ServeHTTP(w, r)
	})

	return p, nil
}

// Proxy serves the Docker API while patching the container truststore.
func (d *ContainerTruststorePatcher) Proxy(srvAddr, dockerHost string) {
	proxySrv, err := d.NewProxyServer(dockerHost)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Handler: proxySrv}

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
	if d.proxySocket != "" {
		ul, err := net.Listen("unix", d.proxySocket)
		if err != nil {
			log.Fatal(err)
		}
		if err := os.Chmod(ul.Addr().String(), 0660); err != nil {
			log.Fatal(err)
		}
		go func() {
			if err := server.Serve(ul); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatal(err)
			}
		}()
	}
	if err := server.Serve(tl); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func setRequestBody(r *http.Request, body []byte) {
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	r.Header.Del("Content-Length")
	if len(body) == 0 {
		r.Body = http.NoBody
	} else {
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
}

func transformBody(fn func([]byte) ([]byte, error), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			log.Fatalf("Failed to read body for request %s: %s", r.URL.Path, err)
		}
		newBody, err := fn(body)
		if err != nil {
			log.Fatalf("Failed to transform body for request %s: %s", r.URL.Path, err)
		}
		setRequestBody(r, newBody)
		next.ServeHTTP(w, r)
	})
}

func resolveOrStatus(dockerClient *httpx.BoundEndpointClient, origID string) (string, int) {
	id, err := resolveContainerID(dockerClient, origID)
	if err == nil {
		return id, 0
	}
	log.Printf("Unable to resolve container ID: %s", err)
	var notFound containerNotFoundError
	if errors.As(err, &notFound) {
		return "", http.StatusNotFound
	}
	return "", http.StatusInternalServerError
}

func (d *ContainerTruststorePatcher) patchBeforeStart(dockerClient *httpx.BoundEndpointClient, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, status := resolveOrStatus(dockerClient, r.PathValue("id"))
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		d.applyContainerPatches(dockerClient, id)
		next.ServeHTTP(w, r)
	})
}

func (d *ContainerTruststorePatcher) unpatchContainer(dockerClient *httpx.BoundEndpointClient, origID string) (string, func(), int) {
	id, status := resolveOrStatus(dockerClient, origID)
	if status != 0 {
		return "", nil, status
	}
	dfs := dockerfs.Filesystem{Client: dockerClient, Container: id}
	patchset := d.leasePatchSet(id)
	if len(patchset.Patches) == 0 {
		return id, patchset.Unlock, 0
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
	return id, func() {
		defer patchset.Unlock()
		repatchContainer(&dfs, id, patchset)
	}, 0
}

// deferredEOFWriter ensures clients don't observe EOF before the handler body and cleanup complete.
// Omitting Content-Length requires net/http to delay framing until handler exit.
type deferredEOFWriter struct {
	w           http.ResponseWriter
	wroteHeader bool
}

func (w *deferredEOFWriter) Header() http.Header { return w.w.Header() }

func (w *deferredEOFWriter) WriteHeader(code int) {
	if !w.wroteHeader && (code < 100 || code >= 200 || code == http.StatusSwitchingProtocols) {
		w.wroteHeader = true
		w.w.Header().Del("Content-Length")
	}
	w.w.WriteHeader(code)
}

func (w *deferredEOFWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.w.Write(p)
}

func (w *deferredEOFWriter) Unwrap() http.ResponseWriter { return w.w }

func (d *ContainerTruststorePatcher) unpatchBeforeExport(dockerClient *httpx.BoundEndpointClient, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, cleanup, status := d.unpatchContainer(dockerClient, r.PathValue("id"))
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		defer cleanup()
		next.ServeHTTP(&deferredEOFWriter{w: w}, r)
	})
}

func (d *ContainerTruststorePatcher) unpatchBeforeCommit(dockerClient *httpx.BoundEndpointClient, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			log.Fatalf("failed to read body for request %s: %v", r.URL.Path, err)
		}
		origID := r.URL.Query().Get("container")
		id, cleanup, status := d.unpatchContainer(dockerClient, origID)
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		defer cleanup()
		// Strip proxy-injected env vars from the commit config.
		// NOTE: Omitting an env var on commit does not delete it because Docker copies
		// any missing keys back from the container's config.
		// See https://github.com/moby/moby/blob/v28.5.2/daemon/commit.go#L39-L61.
		// TODO: Rewrite the committed image config to remove proxy-only env vars.
		var allVars []string
		if d.javaTruststoreEnvVar {
			allVars = append(allVars, javaTruststoreEnvVar)
		}
		if d.proxySocket != "" {
			allVars = append(allVars, dockerEnvVar)
		}
		allVars = append(allVars, d.envVars...)
		allVars = append(allVars, d.truststoreEnvVars...)
		if len(allVars) == 0 {
			if len(body) > 0 {
				setRequestBody(r, body)
			}
			next.ServeHTTP(&deferredEOFWriter{w: w}, r)
			return
		}

		var newBody []byte
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			newBody, err = removeEnvVars(body, allVars)
			if err != nil {
				log.Fatalf("failed to remove env vars for request %s: %s", r.URL.Path, err)
			}
		} else {
			// With a null body, the docker daemon will access the container
			// specifications internally. As such, we need to substitute this out for
			// our own specification.
			origBody := body
			resp, err := dockerClient.Get("/containers/" + id + "/json")
			if err != nil {
				log.Fatalf("failed to fetch container spec for %s: %s", id, err)
			}
			specBytes, err := io.ReadAll(resp.Body)
			if err != nil {
				log.Fatalf("failed to read body for request %s: %s", resp.Request.URL.Path, err)
			}
			resp.Body.Close()
			cnt := make(map[string]any)
			if err = json.Unmarshal(specBytes, &cnt); err != nil {
				log.Fatalf("bad container spec for %s: %s", id, string(specBytes))
			}
			cfg, err := json.Marshal(cnt["Config"])
			if err != nil {
				log.Fatalf("failed to marshal config for %s: %s\n%s", id, err, cnt["Config"])
			}
			newCfg, err := removeEnvVars(cfg, allVars)
			if err != nil {
				log.Fatalf("failed to remove env vars for request %s: %s", r.URL.Path, err)
			}
			resp, err = dockerClient.Post("/commit?container="+id, "application/json", bytes.NewReader(newCfg))
			if err != nil {
				log.Fatalf("failed to commit container for %s: %s\n%s", id, err, string(newCfg))
			}
			img := struct {
				ID string `json:"Id"`
			}{}
			if err := json.NewDecoder(resp.Body).Decode(&img); err != nil {
				log.Fatalf("failed to decode temporary image response for %s: %s", id, err)
			}
			resp.Body.Close()
			createCfg := make(map[string]any)
			if err := json.Unmarshal(newCfg, &createCfg); err != nil {
				log.Fatalf("failed to unmarshal temporary container spec for %s: %s", id, err)
			}
			createCfg["Image"] = img.ID
			createBody, err := json.Marshal(createCfg)
			if err != nil {
				log.Fatalf("failed to marshal temporary container spec for %s: %s", id, err)
			}
			resp, err = dockerClient.Post("/containers/create", "application/json", bytes.NewReader(createBody))
			if err != nil {
				log.Fatalf("failed to create temporary container for %s: %s", id, err)
			}
			container := struct {
				ID string `json:"Id"`
			}{}
			if err := json.NewDecoder(resp.Body).Decode(&container); err != nil {
				log.Fatalf("failed to decode temporary container response for %s: %s", id, err)
			}
			resp.Body.Close()
			newID := container.ID
			defer func() {
				if delReq, err := http.NewRequest(http.MethodDelete, "/containers/"+newID, http.NoBody); err == nil {
					if delResp, err := dockerClient.Do(delReq); err == nil && delResp.Body != nil {
						delResp.Body.Close()
					}
				}
				if delReq, err := http.NewRequest(http.MethodDelete, "/images/"+img.ID, http.NoBody); err == nil {
					if delResp, err := dockerClient.Do(delReq); err == nil && delResp.Body != nil {
						delResp.Body.Close()
					}
				}
			}()
			u := *r.URL
			u.RawQuery = strings.ReplaceAll(u.RawQuery, "container="+origID, "container="+newID)
			r.URL = &u
			newBody = origBody
		}
		if len(body) > 0 {
			setRequestBody(r, newBody)
		}
		next.ServeHTTP(&deferredEOFWriter{w: w}, r)
	})
}
