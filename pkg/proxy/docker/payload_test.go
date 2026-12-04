// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"bytes"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

func TestAddBinding(t *testing.T) {
	for _, tc := range [](struct {
		Body []byte
		Src  string
		Dest string
		Mode string
		Want []byte
	}){
		{[]byte(`{}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["a:b:ro"]}}`)},
		{[]byte(`{"HostConfig":null}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["a:b:ro"]}}`)},
		{[]byte(`{"HostConfig":{}}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["a:b:ro"]}}`)},
		{[]byte(`{"HostConfig":{"Binds":[]}}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["a:b:ro"]}}`)},
		{[]byte(`{"HostConfig":{"Binds":["1:2:ro"]}}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["1:2:ro","a:b:ro"]}}`)},
	} {
		got, err := addBinding(tc.Body, tc.Src, tc.Dest, tc.Mode)
		if err != nil {
			t.Fatalf("addBinding(%s, %v, %v, %v): got=%s, want=%s", tc.Body, tc.Src, tc.Dest, tc.Mode, err, tc.Want)
		}
		if bytes.Compare(tc.Want, got) != 0 {
			t.Fatalf("addBinding(%s, %v, %v, %v): got=%s, want=%s", tc.Body, tc.Src, tc.Dest, tc.Mode, got, tc.Want)
		}
	}
}

func TestAddAnonymousVolume(t *testing.T) {
	for _, tc := range []struct {
		Body   string
		Target string
		Want   string
	}{
		{`{}`, "/var/cache", `{"HostConfig":{"Mounts":[{"Target":"/var/cache","Type":"volume"}]}}`},
		{`{"HostConfig":null}`, "/var/cache", `{"HostConfig":{"Mounts":[{"Target":"/var/cache","Type":"volume"}]}}`},
		{`{"HostConfig":{}}`, "/var/cache", `{"HostConfig":{"Mounts":[{"Target":"/var/cache","Type":"volume"}]}}`},
		{`{"HostConfig":{"Mounts":[]}}`, "/var/cache", `{"HostConfig":{"Mounts":[{"Target":"/var/cache","Type":"volume"}]}}`},
		{`{"HostConfig":{"Mounts":[{"Target":"/data","Type":"bind"}]}}`, "/var/cache", `{"HostConfig":{"Mounts":[{"Target":"/data","Type":"bind"},{"Target":"/var/cache","Type":"volume"}]}}`},
	} {
		got, err := addAnonymousVolume([]byte(tc.Body), tc.Target)
		if err != nil {
			t.Fatalf("addAnonymousVolume(%s, %q): got=%v, want=%s", tc.Body, tc.Target, err, tc.Want)
		}
		if string(got) != tc.Want {
			t.Fatalf("addAnonymousVolume(%s, %q): got=%s, want=%s", tc.Body, tc.Target, got, tc.Want)
		}
	}
}

func TestGetNetwork(t *testing.T) {
	testCases := []struct {
		name         string
		imageSpec    []byte
		wantNetwork  string
		wantErr      bool
		wantNotExist bool
	}{
		{
			name:        "Valid network mode",
			imageSpec:   []byte(`{"HostConfig": {"NetworkMode": "bridge"}}`),
			wantNetwork: "bridge",
		},
		{
			name:         "Missing HostConfig",
			imageSpec:    []byte(`{}`),
			wantErr:      true,
			wantNotExist: true,
		},
		{
			name:         "Missing NetworkMode",
			imageSpec:    []byte(`{"HostConfig": {}}`),
			wantErr:      true,
			wantNotExist: true,
		},
		{
			name:         "Null spec",
			imageSpec:    []byte(`null`),
			wantErr:      true,
			wantNotExist: true,
		},
		{
			name:      "Invalid JSON",
			imageSpec: []byte(`{"HostConfig": {`),
			wantErr:   true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gotNetwork, err := getNetwork(tc.imageSpec)
			if (err != nil) != tc.wantErr {
				t.Errorf("getNetwork() error = %v, wantErr %v", err, tc.wantErr)
				return
			}
			if errors.Is(err, fs.ErrNotExist) != tc.wantNotExist {
				t.Errorf("getNetwork() error = %v, wantNotExist %v", err, tc.wantNotExist)
			}
			if gotNetwork != tc.wantNetwork {
				t.Errorf("getNetwork() = %v, want %v", gotNetwork, tc.wantNetwork)
			}
		})
	}
}

func TestSetNetwork(t *testing.T) {
	testCases := []struct {
		name       string
		imageSpec  []byte
		newNetwork string
		wantSpec   []byte
		wantErr    bool
	}{
		{
			name:       "Set new network",
			imageSpec:  []byte(`{"HostConfig": {"NetworkMode": "bridge"}}`),
			newNetwork: "host",
			wantSpec:   []byte(`{"HostConfig":{"NetworkMode":"host"}}`),
		},
		{
			name:       "Add network",
			imageSpec:  []byte(`{"HostConfig": {}}`),
			newNetwork: "host",
			wantSpec:   []byte(`{"HostConfig":{"NetworkMode":"host"}}`),
		},
		{
			name:       "Missing HostConfig",
			imageSpec:  []byte(`{}`),
			newNetwork: "host",
			wantSpec:   []byte(`{"HostConfig":{"NetworkMode":"host"}}`),
		},
		{
			name:       "Clears stale EndpointsConfig",
			imageSpec:  []byte(`{"HostConfig":{"NetworkMode":"default"},"NetworkingConfig":{"EndpointsConfig":{"default":{}}}}`),
			newNetwork: "container:build",
			wantSpec:   []byte(`{"HostConfig":{"NetworkMode":"container:build"},"NetworkingConfig":{}}`),
		},
		{
			name:       "Null spec",
			imageSpec:  []byte(`null`),
			newNetwork: "host",
			wantErr:    true,
		},
		{
			name:       "Invalid JSON",
			imageSpec:  []byte(`{"HostConfig": {`),
			newNetwork: "host",
			wantErr:    true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gotSpec, err := setNetwork(tc.imageSpec, tc.newNetwork)
			if (err != nil) != tc.wantErr {
				t.Errorf("setNetwork() error = %v, wantErr %v", err, tc.wantErr)
				return
			}
			if tc.wantErr {
				return
			}
			if !bytes.Equal(gotSpec, tc.wantSpec) {
				t.Errorf("setNetwork() = %s, want %s", gotSpec, tc.wantSpec)
			}
		})
	}
}

func TestGetEnvVar(t *testing.T) {
	for _, tc := range [](struct {
		Body    []byte
		Var     string
		Want    string
		WantErr error
	}){
		{[]byte(`{}`), "FOO", "", fs.ErrNotExist},
		{[]byte(`{"Env":["BAR="]}`), "FOO", "", fs.ErrNotExist},
		{[]byte(`{"Env":["FOO="]}`), "FOO", "", nil},
		{[]byte(`{"Env":["FOO=a"]}`), "FOO", "a", nil},
		{[]byte(`{"Env":["FOO='a'"]}`), "FOO", "'a'", nil},
		{[]byte(`{"Env":["FOO='a'", "FOO='b'"]}`), "FOO", "'b'", nil},
	} {
		got, err := getEnvVar(tc.Body, tc.Var)
		if tc.WantErr != nil {
			if err.Error() != tc.WantErr.Error() {
				t.Fatalf("getEnvVar(%s, %v): got=%s, want=%s", tc.Body, tc.Var, err, tc.Want)
			}
		}
		if strings.Compare(tc.Want, got) != 0 {
			t.Fatalf("getEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Var, got, tc.Want)
		}
	}
}

func TestAddEnvVars(t *testing.T) {
	for _, tc := range [](struct {
		Body []byte
		Vars []string
		Want []byte
	}){
		{[]byte(`{}`), []string{"FOO="}, []byte(`{"Env":["FOO="]}`)},
		{[]byte(`{"Env":null}`), []string{"FOO="}, []byte(`{"Env":["FOO="]}`)},
		{[]byte(`{"Env":[]}`), []string{"FOO="}, []byte(`{"Env":["FOO="]}`)},
		{[]byte(`{"Env":["BAR="]}`), []string{"FOO="}, []byte(`{"Env":["BAR=","FOO="]}`)},
		{[]byte(`{"Env":[]}`), []string{"FOO=", "BAR="}, []byte(`{"Env":["FOO=","BAR="]}`)},
		{[]byte(`{"Env":[]}`), []string{"FOO=foo"}, []byte(`{"Env":["FOO=foo"]}`)},
	} {
		got, err := addEnvVars(tc.Body, tc.Vars)
		if err != nil {
			t.Fatalf("addEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Vars, err, tc.Want)
		}
		if bytes.Compare(tc.Want, got) != 0 {
			t.Fatalf("addEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Vars, got, tc.Want)
		}
	}
}

func TestRemoveEnvVars(t *testing.T) {
	for _, tc := range [](struct {
		Body []byte
		Vars []string
		Want []byte
	}){
		{[]byte(`{}`), []string{"FOO"}, []byte(`{}`)},
		{[]byte(`{"Env":[]}`), []string{"FOO"}, []byte(`{"Env":[]}`)},
		{[]byte(`{"Env":["FOO="]}`), []string{"FOO"}, []byte(`{"Env":[]}`)},
		{[]byte(`{"Env":["FOO=","BAR="]}`), []string{"FOO"}, []byte(`{"Env":["BAR="]}`)},
		{[]byte(`{"Env":["BAR=","FOO="]}`), []string{"FOO"}, []byte(`{"Env":["BAR="]}`)},
		{[]byte(`{"Env":["BAR=","FOO="]}`), []string{"FOO", "BAR"}, []byte(`{"Env":[]}`)},
		{[]byte(`{"Env":["BAR=old","BAR=new","FOO=new"]}`), []string{"BAR", "FOO"}, []byte(`{"Env":["BAR=old"]}`)},
		{[]byte(`{"Env":["BAR=","BAZ=","FOO="]}`), []string{"BAR"}, []byte(`{"Env":["BAZ=","FOO="]}`)},
		{[]byte(`{"Env":["FOO=foo"]}`), []string{"FOO=foo"}, []byte(`{"Env":[]}`)},
		{[]byte(`{"Env":["FOO=foo"]}`), []string{"FOO=bar"}, []byte(`{"Env":["FOO=foo"]}`)},
		{[]byte(`{"Env":["FOO=old","FOO=new"]}`), []string{"FOO=old"}, []byte(`{"Env":["FOO=new"]}`)},
	} {
		origVars := slices.Clone(tc.Vars)
		got, err := removeEnvVars(tc.Body, tc.Vars)
		if err != nil {
			t.Fatalf("removeEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Vars, err, tc.Want)
		}
		if bytes.Compare(tc.Want, got) != 0 {
			t.Fatalf("removeEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Vars, got, tc.Want)
		}
		if !slices.Equal(tc.Vars, origVars) {
			t.Fatalf("removeEnvVars mutated varNames: got=%v, want=%v", tc.Vars, origVars)
		}
	}
}
