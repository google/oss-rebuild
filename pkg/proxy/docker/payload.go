// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"encoding/json"
	iofs "io/fs"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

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

func addAnonymousVolume(imageSpec []byte, target string) (newSpec []byte, err error) {
	img := make(map[string]any)
	if err = json.Unmarshal(imageSpec, &img); err != nil {
		return nil, errors.Errorf("failed to unmarshal json: %s\nBody: %s", err, string(imageSpec))
	}
	hostConfig, err := ensureHostConfig(img, imageSpec)
	if err != nil {
		return nil, err
	}
	mount := map[string]any{"Type": "volume", "Target": target}
	mountsObj, ok := hostConfig["Mounts"]
	if !ok || mountsObj == nil {
		hostConfig["Mounts"] = []any{mount}
	} else {
		mounts, ok := mountsObj.([]any)
		if !ok {
			return nil, errors.Errorf("unexpected type of HostConfig.Mounts\nBody: %s", string(imageSpec))
		}
		hostConfig["Mounts"] = append(mounts, mount)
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

// removeEnvVars reverses addEnvVars by removing the last matching Env entry
// for each item in varNames. Each item may be a bare key ("FOO") or an exact
// "KEY=VAL" string.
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
	remaining := slices.Clone(varNames)
	stripped := make([]string, 0)
	for i := range envs {
		env, ok := envs[len(envs)-i-1].(string)
		if !ok {
			return nil, errors.Errorf("unexpected type of Env #%d\nBody: %s", i, string(imageSpec))
		}
		var j int
		var varName string
		for j, varName = range remaining {
			if env == varName || strings.HasPrefix(env, varName+"=") {
				goto skip
			}
		}
		stripped = append(stripped, env)
		continue
	skip:
		remaining[j] = remaining[len(remaining)-1]
		remaining = remaining[:len(remaining)-1]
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
