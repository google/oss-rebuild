// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package gcb

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"log"
	"path"
	"strings"
	"text/template"

	"github.com/google/oss-rebuild/internal/shell"
	"github.com/google/oss-rebuild/internal/textwrap"
	"github.com/google/oss-rebuild/pkg/build"
	"github.com/google/oss-rebuild/pkg/build/timing"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/pkg/errors"
	"google.golang.org/api/cloudbuild/v1"
)

// upload struct for asset upload template
type upload struct {
	From string
	To   string
}

// tetragonPolicyTpls contains the Tetragon policy templates used for build syscall monitoring.
// NOTE: $TETRAGON_PID, $SYSGRAPH_PID, and $PROXY_PID are shell variable placeholders
// expanded at runtime using each container's host PID inside an unquoted heredoc.
var tetragonPolicyTpls = []*template.Template{
	template.Must(template.New("sysgraph").Parse(`apiVersion: cilium.io/v1alpha1
kind: TracingPolicy
metadata:
  name: "sysgraph"
spec:
  lists:
  - name: "pipe"
    values:
    - "sys_pipe"
    - "sys_pipe2"
    type: "syscalls"
  - name: "dup"
    values:
    - "sys_dup"
    - "sys_dup2"
    - "sys_dup3"
    type: "syscalls"
  kprobes:
  - call: "security_file_permission"
    syscall: false
    args:
    - index: 0
      type: "file" # (struct file *) used for getting the path
    - index: 1
      type: "int" # 0x04 is MAY_READ, 0x02 is MAY_WRITE
    selectors:
    - matchNamespaces:
      - namespace: Pid
        operator: NotIn
        values:
        - "host_ns"
      matchPIDs:
      - operator: NotIn
        followForks: true
        isNamespacePID: false
        values:
        {{- range .}}
        - {{.}}
        {{- end}}
  - call: "security_mmap_file"
    syscall: false
    args:
    - index: 0
      type: "file" # (struct file *) used for getting the path
    - index: 1
      type: "uint64" # the prot flags PROT_READ(0x01), PROT_WRITE(0x02), PROT_EXEC(0x04)
    - index: 2
      type: "uint32" # the mmap flags (i.e. MAP_SHARED, ...)
    selectors:
    - matchNamespaces:
      - namespace: Pid
        operator: NotIn
        values:
        - "host_ns"
      matchPIDs:
      - operator: NotIn
        followForks: true
        isNamespacePID: false
        values:
        {{- range .}}
        - {{.}}
        {{- end}}
  - call: "security_path_truncate"
    syscall: false
    args:
    - index: 0
      type: "path" # (struct path *) used for getting the path
    selectors:
    - matchNamespaces:
      - namespace: Pid
        operator: NotIn
        values:
        - "host_ns"
      matchPIDs:
      - operator: NotIn
        followForks: true
        isNamespacePID: false
        values:
        {{- range .}}
        - {{.}}
        {{- end}}
  - call: "security_path_rename"
    syscall: false
    args:
    - index: 0
      type: "path"
    - index: 1
      type: "dentry"
    - index: 2
      type: "path"
    - index: 3
      type: "dentry"
    selectors:
    - matchNamespaces:
      - namespace: Pid
        operator: NotIn
        values:
        - "host_ns"
      matchPIDs:
      - operator: NotIn
        followForks: true
        isNamespacePID: false
        values:
        {{- range .}}
        - {{.}}
        {{- end}}
  - call: "security_path_unlink"
    syscall: false
    args:
    - index: 0
      type: "path"
    - index: 1
      type: "dentry"
    selectors:
    - matchNamespaces:
      - namespace: Pid
        operator: NotIn
        values:
        - "host_ns"
      matchPIDs:
      - operator: NotIn
        followForks: true
        isNamespacePID: false
        values:
        {{- range .}}
        - {{.}}
        {{- end}}
  - call: "list:dup"
    syscall: true
    args:
    - index: 0
      type: "int"
      label: "old_fd"
    - index: 1
      type: "int"
      label: "new_fd"
    selectors:
    - matchNamespaces:
      - namespace: Pid
        operator: NotIn
        values:
        - "host_ns"
      matchPIDs:
      - operator: NotIn
        followForks: true
        isNamespacePID: false
        values:
        {{- range .}}
        - {{.}}
        {{- end}}
      matchArgs:
      - index: 1
        operator: Equal
        values:
        - "0"
        - "1"
  - call: "list:pipe"
    syscall: true
    args:
    - index: 0
      type: "uint64"
      label: "fd[2]"
    selectors:
    - matchNamespaces:
      - namespace: Pid
        operator: NotIn
        values:
        - "host_ns"
      matchPIDs:
      - operator: NotIn
        followForks: true
        isNamespacePID: false
        values:
        {{- range .}}
        - {{.}}
        {{- end}}
  - call: "tcp_connect"
    syscall: false
    args:
    - index: 0
      type: "sock"
    selectors:
    - matchNamespaces:
      - namespace: Pid
        operator: NotIn
        values:
        - "host_ns"
      matchPIDs:
      - operator: NotIn
        followForks: true
        isNamespacePID: false
        values:
        {{- range .}}
        - {{.}}
        {{- end}}
`)),
}

func renderTetragonPolicies(hasSysgraph, hasProxy bool) ([]string, error) {
	pids := []string{"$TETRAGON_PID"}
	if hasSysgraph {
		pids = append(pids, "$SYSGRAPH_PID")
	}
	if hasProxy {
		pids = append(pids, "$PROXY_PID")
	}
	policies := make([]string, len(tetragonPolicyTpls))
	for i, tpl := range tetragonPolicyTpls {
		var buf bytes.Buffer
		if err := tpl.Execute(&buf, pids); err != nil {
			return nil, err
		}
		policies[i] = buf.String()
	}
	return policies, nil
}

var proxyCertEnvVars = []string{
	"PIP_CERT",
	"CURL_CA_BUNDLE",
	"NODE_EXTRA_CA_CERTS",
	"CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE",
	"NIX_SSL_CERT_FILE",
	"SSL_CERT_FILE",
}

func proxyCertPaths(os build.OS) (certDir, certBundle string) {
	switch os {
	case build.CentOS:
		return "/etc/pki/ca-trust/source/anchors", "/etc/pki/tls/cert.pem"
	default:
		return "/usr/local/share/ca-certificates", "/etc/ssl/certs/ca-certificates.crt"
	}
}

type gcbContainerArgs struct {
	rebuild.Instructions
	BaseImage      string
	OS             build.OS
	PackageManager build.PackageManagerCommands
	UseTimewarp    bool
	TimewarpURL    string
	TimewarpAuth   bool
	CertEnvVars    []string
	CertDir        string
	CertBundle     string
}

// gcbDockerfileTpl generates Dockerfiles for use in GCB
// NOTE: RPM images install netcat by path since it is packaged as nc on EL6 and nmap-ncat on EL7+.
// NOTE: Layer mappings must be kept in sync with dockerfileLayers.
var gcbDockerfileTpl = template.Must(
	template.New("gcb dockerfile").Funcs(template.FuncMap{
		"indent": func(s string) string { return strings.ReplaceAll(s, "\n", "\n ") },
		"join":   func(sep string, s []string) string { return strings.Join(s, sep) },
		"list":   func(items ...string) []string { return items },
		"quote":  shell.Quote,
	}).Parse(
		textwrap.Dedent(`
			#syntax=docker/dockerfile:1.10
			FROM {{.BaseImage}}
			RUN {{if .CertDir}}--mount=type=bind,from=certs,dst=/var/cache/proxy {{end}}{{range .CertEnvVars}}--mount=type=secret,id=PROXYCERT,env={{.}} {{end}}{{if .TimewarpAuth}}--mount=type=secret,id=auth_header {{end}}sed 's/^ //' <<'EOF' | sh
			 set -eux
			{{- if .CertDir}}
			 mkdir -p {{.CertDir}} && cp /var/cache/proxy/proxy.crt {{.CertDir}}/proxy.crt
			 [ ! -f {{.CertBundle}} ] || cat /var/cache/proxy/proxy.crt >> {{.CertBundle}}
			{{- end}}
			{{- if .UseTimewarp}}
			 {{- if eq .OS "alpine"}}
			 {{.PackageManager.InstallCommand (list "curl")}}
			 {{- else if eq .OS "centos"}}
			 {{.PackageManager.InstallCommand (list "curl" "/usr/bin/nc")}}
			 {{- else}}
			 {{.PackageManager.UpdateCmd}}
			 {{.PackageManager.InstallCommand (list "curl" "netcat-openbsd")}}
			 {{- end}}
			 curl -f {{if .TimewarpAuth}}-H @/run/secrets/auth_header {{end}}{{.TimewarpURL}} > timewarp
			 chmod +x timewarp
			{{- else if eq .OS "debian"}}
			 {{.PackageManager.UpdateCmd}}
			{{- end}}
			{{- if .Instructions.Requires.SystemDeps }}
			 {{.PackageManager.InstallCommand .Instructions.Requires.SystemDeps}}
			{{- end}}
			EOF
			RUN {{range .CertEnvVars}}--mount=type=secret,id=PROXYCERT,env={{.}} {{end}}sed 's/^ //' <<'EOF' | sh
			 set -eux
			 mkdir /src && cd /src
			 {{- if .Instructions.Source}}
			 {{.Instructions.Source | indent}}
			 {{- end}}
			EOF
			{{- if .Instructions.Deps}}
			RUN {{range .CertEnvVars}}--mount=type=secret,id=PROXYCERT,env={{.}} {{end}}sed 's/^ //' <<'EOF' | sh
			 set -eux
			{{- if .UseTimewarp}}
			 ./timewarp -port 8080 &
			 while ! nc -z localhost 8080;do sleep 1;done
			{{- end}}
			 cd /src
			 {{.Instructions.Deps | indent}}
			EOF
			{{- end}}
			RUN sed 's/^ //' <<'EOF' >/build
			 set -eux
			 {{.Instructions.Build | indent}}
			 mkdir /out && cp /src/{{.Instructions.OutputPath | quote}} /out/
			EOF
			WORKDIR "/src"
			ENTRYPOINT ["/bin/sh","/build"]
			`)[1:], // remove leading newline
	))

// dockerfileLayers declares gcbDockerfileTpl's instruction shape.
// NOTE: Template conditionals vary only script contents, never the sequence.
func dockerfileLayers(hasDeps bool) timing.Layers {
	l := timing.Layers{Appended: 5, Setup: 0, Source: 1, Deps: -1}
	if hasDeps {
		l.Appended, l.Deps = 6, 2
	}
	return l
}

// gcbStandardBuildTpl generates standard build scripts for Cloud Build steps
var gcbStandardBuildTpl = template.Must(
	template.New("gcb standard build script").Parse(
		textwrap.Dedent(`
			#!/usr/bin/env bash
			set -eux
			echo 'Starting rebuild for {{.TargetStr}}'
			{{- if .UseSyscallMonitor}}
			mkdir -p /workspace/tetragon/
			{{- if .TetragonSysgraphURL}}
			export TID=$(docker run --name=tetragon --detach --pid=host --cgroupns=host --privileged -v=/workspace/tetragon/:/workspace/tetragon/ -v=/sys/kernel/btf/vmlinux:/var/lib/tetragon/btf quay.io/cilium/tetragon:v1.4.1 /usr/bin/tetragon --tracing-policy-dir=/workspace/tetragon/ --server-address=unix:///workspace/tetragon/tetragon.sock --rb-size=10M --rb-queue-size=10M --event-queue-size=10000000)
			{{- else}}
			touch /workspace/tetragon.jsonl
			export TID=$(docker run --name=tetragon --detach --pid=host --cgroupns=host --privileged -v=/workspace/tetragon.jsonl:/workspace/tetragon.jsonl -v=/workspace/tetragon/:/workspace/tetragon/ -v=/sys/kernel/btf/vmlinux:/var/lib/tetragon/btf quay.io/cilium/tetragon:v1.4.1 /usr/bin/tetragon --tracing-policy-dir=/workspace/tetragon/ --export-filename=/workspace/tetragon.jsonl --export-file-max-size-mb=2048)
			{{- end}}
			grep -q "Listening for events..." <(docker logs --follow $TID 2>&1) || (docker logs $TID && exit 1)
			TETRAGON_PID=$(docker inspect -f '{{printf "%s" "{{.State.Pid}}"}}' tetragon)
			{{- end}}
			{{- if or .TimewarpAuth .TetragonSysgraphAuth}}
			curl -H Metadata-Flavor:Google http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/{{.ServiceAccountEmail}}/token | sed -nE 's/.*"access_token": *"([^"]+)".*/\1/p' > /tmp/token
			(printf "Authorization: Bearer "; cat /tmp/token) > /tmp/auth_header
			{{- end}}
			{{- if .UseSyscallMonitor}}
			{{- if .TetragonSysgraphURL}}
			curl -f {{if .TetragonSysgraphAuth}}-H @/tmp/auth_header {{end}}{{.TetragonSysgraphURL}} > tetragon_sysgraph
			chmod +x tetragon_sysgraph
			docker run --name=sysgraph --detach --cpu-shares=5120 -v=/workspace/:/workspace/ docker.io/library/alpine:3.21 /workspace/tetragon_sysgraph -server unix:///workspace/tetragon/tetragon.sock -output /workspace/sysgraph.zip
			docker logs --follow sysgraph &
			SYSGRAPH_PID=$(docker inspect -f '{{printf "%s" "{{.State.Pid}}"}}' sysgraph)
			{{- end}}
			{{- range $i, $policy := .SyscallPolicies}}
			cat > /workspace/tetragon/policy_{{$i}}.yaml <<EOPOLICY
			{{$policy}}EOPOLICY
			docker exec tetragon tetra tracingpolicy add /workspace/tetragon/policy_{{$i}}.yaml
			{{- end}}
			{{- end}}
			cat <<'EOS' | docker buildx build {{if .TimewarpAuth}}--secret id=auth_header,src=/tmp/auth_header {{end}}--tag=img -
			{{.Dockerfile}}
			EOS
			docker run {{if .Privileged}}--privileged -v=/var/run/docker.sock:/var/run/docker.sock {{end}}--name=container img{{if .RunExitCode}} || { exit {{.RunExitCode}}; } 2>/dev/null{{end}}
			{{- if .UseSyscallMonitor}}
			echo '=== Build finished, signaling sysgraph to drain ==='
			{{- if .TetragonSysgraphURL}}
			docker kill -s USR1 sysgraph || true
			docker wait sysgraph || true
			docker stop -t 5 tetragon
			{{- else}}
			docker stop -t 30 tetragon
			{{- end}}
			{{- end}}
			`)[1:], // remove leading newline
	))

// gcbProxyBuildTpl generates proxy-enabled build scripts for Cloud Build steps
// NOTE(impl): There are a number of factors complicating this harness that warrant some explanation.
//   - Overview: The proxy and build are executed in separate containers. All
//     HTTP traffic is redirected to the proxy from the build AND containers
//     created from the build (i.e. buildx workers).
//   - Network basics: The top-level container uses the pre-allocated
//     "cloudbuild" network on GCB. We create a separate "proxynet" network to
//     bridge the build and the proxy. The proxy is also connected to the
//     "cloudbuild" network so its admin server is accessible from the
//     top-level container to retrieve the network log.
//   - Network namespaces: We use iptables to redirect traffic to the proxy.
//     iptables is configured per-network namespace. Crucially, Docker networks
//     are not the same as network namespaces! By default, though, each
//     container is allocated its own namespace even if they're connected to
//     the same network. So to apply iptables rules to the build container, we
//     need to ensure they all execute the iptables rules (which requires root)
//     in that same container. But to ensure the same for all derivative
//     containers of the build, we need those same iptables rules. Luckily,
//     Docker does allow you to specify "container:<NAME>" as the container
//     network which joins both the same network AND the same network
//     namespace. So we use the proxy to enforce that all new containers use
//     the "container:build" network.
//   - Egress: The build's namespace redirects non-loopback HTTP, TLS, and DNS
//     traffic to the proxy and rejects Docker's embedded resolver (127.0.0.11)
//     and all other non-loopback output. Both /etc/resolv.conf and buildkit's
//     [dns] config point at the proxy DNS listener, which forwards permitted
//     queries to the configured resolver.
//   - User setup: The proxy runs as a dedicated non-root system user inside
//     the proxy container. Since user namespaces are not shared between
//     containers, we create the user at the top level and recreate it with the
//     same UID inside the proxy container.
//   - Docker socket access: The proxy listens on a unix socket in a directory
//     mounted only into the build container and privileged runtime containers
//     so unprivileged build steps cannot reach the Docker API. Ownership of
//     the host socket and proxy socket directory is granted to the proxy user.
//   - Docker build: To ensure the proxy cert is trusted during the build, the
//     Dockerfile installs the proxy certificate into the OS truststore during
//     setup and sets truststore env vars on network RUN instructions via
//     BuildKit secrets.
//
// TODO: Support IPv6.
var gcbProxyBuildTpl = template.Must(
	template.New("gcb proxy build script").Funcs(template.FuncMap{
		"join": func(sep string, s []string) string { return strings.Join(s, sep) },
	}).Parse(
		textwrap.Dedent(`
			#!/usr/bin/env bash
			set -eux
			echo 'Starting rebuild for {{.TargetStr}}'
			{{- if or .ProxyAuth .TimewarpAuth .TetragonSysgraphAuth}}
			curl -H Metadata-Flavor:Google http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/{{.ServiceAccountEmail}}/token | sed -nE 's/.*"access_token": *"([^"]+)".*/\1/p' > /tmp/token
			(printf "Authorization: Bearer "; cat /tmp/token) > /tmp/auth_header
			{{- end}}
			curl -f {{if .ProxyAuth}}-H @/tmp/auth_header {{end -}} {{.ProxyURL}} > proxy
			chmod +x proxy
			docker network create proxynet
			useradd --system {{.User}}
			uid=$(id -u {{.User}})
			dnsIP=$(getent ahostsv4 {{.DNSServer}})
			dnsIP=${dnsIP%% *}
			mkdir -p /workspace/proxy_sock
			docker run --detach --name=proxy --network=proxynet --privileged -v=/workspace/proxy:/workspace/proxy -v=/workspace/proxy_sock:/workspace/proxy_sock -v=/var/run/docker.sock:/var/run/docker.sock --entrypoint /bin/sh gcr.io/cloud-builders/docker -euxc '
				useradd --system --non-unique --uid '$uid' {{.User}}
				chown {{.User}} /workspace/proxy
				chown {{.User}} /workspace/proxy_sock
				chown {{.User}} /var/run/docker.sock
				su - {{.User}} -c "/workspace/proxy \
					-verbose=true \
					-http_addr=:{{.HTTPPort}} \
					-tls_addr=:{{.TLSPort}} \
					-dns_addr=:{{.DNSPort}} \
					-dns_upstream='$dnsIP':53 \
					-ctrl_addr=:{{.CtrlPort}} \
					-docker_addr=unix:///workspace/proxy_sock/docker.sock \
					-docker_socket=/var/run/docker.sock \
					-docker_truststore_env_vars={{join "," .CertEnvVars}} \
					-docker_network=container:build \
					-docker_java_truststore=true"
			'
			proxyIP=$(docker inspect -f '{{printf "%s" "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}"}}' proxy)
			docker network connect cloudbuild proxy
			{{- /* NOTE: File-based mounting does not appear to work here so use an env var. */ -}}
			{{- if .TimewarpAuth}}
			(printf 'HEADER='; cat /tmp/auth_header) > /tmp/envfile
			{{- end}}
			docker run --detach --name=build --network=proxynet --dns="$proxyIP" -v=/workspace/proxy_sock:/workspace/proxy_sock --entrypoint=/bin/sh {{if .TimewarpAuth}}--env-file /tmp/envfile {{end}}gcr.io/cloud-builders/docker -c 'sleep infinity'
			docker exec --privileged build /bin/sh -euxc '
				mkdir -p /var/cache/proxy
				curl -f --retry 5 --retry-connrefused http://proxy:{{.CtrlPort}}/cert > /var/cache/proxy/proxy.crt
				echo "nameserver '$proxyIP'" > /etc/resolv.conf
				iptables -t nat -A OUTPUT -o lo -j RETURN
				iptables -t nat -A OUTPUT -p tcp --dport {{.HTTPPort}} -j ACCEPT
				iptables -t nat -A OUTPUT -p tcp --dport {{.TLSPort}} -j ACCEPT
				iptables -t nat -A OUTPUT -p udp --dport {{.DNSPort}} -j ACCEPT
				iptables -t nat -A OUTPUT -p tcp --dport {{.DNSPort}} -j ACCEPT
				iptables -t nat -A OUTPUT -p udp --dport 53 -j DNAT --to-destination '$proxyIP':{{.DNSPort}}
				iptables -t nat -A OUTPUT -p tcp --dport 53 -j DNAT --to-destination '$proxyIP':{{.DNSPort}}
				iptables -t nat -A OUTPUT -p tcp --dport 80 -j DNAT --to-destination '$proxyIP':{{.HTTPPort}}
				iptables -t nat -A OUTPUT -p tcp --dport 443 -j DNAT --to-destination '$proxyIP':{{.TLSPort}}
				iptables -P OUTPUT DROP
				iptables -A OUTPUT -d 127.0.0.11 -j REJECT
				iptables -A OUTPUT -o lo -j ACCEPT
				iptables -A OUTPUT -p tcp -d '$proxyIP' --dport {{.HTTPPort}} -j ACCEPT
				iptables -A OUTPUT -p tcp -d '$proxyIP' --dport {{.TLSPort}} -j ACCEPT
				iptables -A OUTPUT -p udp -d '$proxyIP' --dport {{.DNSPort}} -j ACCEPT
				iptables -A OUTPUT -p tcp -d '$proxyIP' --dport {{.DNSPort}} -j ACCEPT
				iptables -A OUTPUT -j REJECT
				if ip6tables -L OUTPUT >/dev/null 2>&1; then
					ip6tables -P OUTPUT DROP
					ip6tables -A OUTPUT -o lo -j ACCEPT
					ip6tables -A OUTPUT -j REJECT
				fi
			'
			{{- if .UseSyscallMonitor}}
			mkdir -p /workspace/tetragon/
			{{- if .TetragonSysgraphURL}}
			export TID=$(docker run --name=tetragon --detach --pid=host --cgroupns=host --privileged -v=/workspace/tetragon/:/workspace/tetragon/ -v=/sys/kernel/btf/vmlinux:/var/lib/tetragon/btf quay.io/cilium/tetragon:v1.4.1 /usr/bin/tetragon --tracing-policy-dir=/workspace/tetragon/ --server-address=unix:///workspace/tetragon/tetragon.sock --rb-size=10M --rb-queue-size=10M --event-queue-size=10000000)
			{{- else}}
			touch /workspace/tetragon.jsonl
			export TID=$(docker run --name=tetragon --detach --pid=host --cgroupns=host --privileged -v=/workspace/tetragon.jsonl:/workspace/tetragon.jsonl -v=/workspace/tetragon/:/workspace/tetragon/ -v=/sys/kernel/btf/vmlinux:/var/lib/tetragon/btf quay.io/cilium/tetragon:v1.4.1 /usr/bin/tetragon --tracing-policy-dir=/workspace/tetragon/ --export-filename=/workspace/tetragon.jsonl --export-file-max-size-mb=2048)
			{{- end}}
			grep -q "Listening for events..." <(docker logs --follow $TID 2>&1) || (docker logs $TID && exit 1)
			TETRAGON_PID=$(docker inspect -f '{{printf "%s" "{{.State.Pid}}"}}' tetragon)
			{{- if .TetragonSysgraphURL}}
			curl -f {{if .TetragonSysgraphAuth}}-H @/tmp/auth_header {{end}}{{.TetragonSysgraphURL}} > tetragon_sysgraph
			chmod +x tetragon_sysgraph
			docker run --name=sysgraph --detach --cpu-shares=5120 -v=/workspace/:/workspace/ docker.io/library/alpine:3.21 /workspace/tetragon_sysgraph -server unix:///workspace/tetragon/tetragon.sock -output /workspace/sysgraph.zip
			docker logs --follow sysgraph &
			SYSGRAPH_PID=$(docker inspect -f '{{printf "%s" "{{.State.Pid}}"}}' sysgraph)
			{{- end}}
			PROXY_PID=$(docker inspect -f '{{printf "%s" "{{.State.Pid}}"}}' proxy)
			{{- range $i, $policy := .SyscallPolicies}}
			cat > /workspace/tetragon/policy_{{$i}}.yaml <<EOPOLICY
			{{$policy}}EOPOLICY
			docker exec tetragon tetra tracingpolicy add /workspace/tetragon/policy_{{$i}}.yaml
			{{- end}}
			{{- end}}
			cat <<'EOS' > /Dockerfile
			{{.Dockerfile}}
			EOS
			docker cp /Dockerfile build:/Dockerfile
			docker exec build /bin/sh -euxc '
				export DOCKER_HOST=unix:///workspace/proxy_sock/docker.sock PROXYCERT={{.CertPath}}{{if .TimewarpAuth}} HEADER{{end}}
				printf "[dns]\nnameservers = [\"%s\"]\n" '$proxyIP' > /buildkitd.toml
				docker buildx create --name proxied --bootstrap --driver docker-container --driver-opt network=container:build --buildkitd-config /buildkitd.toml
				cat /Dockerfile | docker buildx build --builder proxied --build-context certs=/var/cache/proxy --secret id=PROXYCERT {{if .TimewarpAuth}}--secret id=auth_header,env=HEADER {{end}}--load --tag=img -
				docker run {{if .Privileged}}--privileged -v=/workspace/proxy_sock:/workspace/proxy_sock -e DOCKER_HOST {{end}}--name=container img{{if .RunExitCode}} || { exit {{.RunExitCode}}; } 2>/dev/null{{end}}
			'
			{{- if .UseSyscallMonitor}}
			echo '=== Build finished, signaling sysgraph to drain ==='
			{{- if .TetragonSysgraphURL}}
			docker kill -s USR1 sysgraph || true
			docker wait sysgraph || true
			docker stop -t 5 tetragon
			{{- else}}
			docker stop -t 30 tetragon
			{{- end}}
			{{- end}}
			curl http://proxy:{{.CtrlPort}}/summary > /workspace/netlog.json
			`)[1:], // remove leading newline
	))

// Planner generates Google Cloud Build execution plans
type Planner struct {
	// GCB-specific configuration
	serviceAccount string

	// Internal configuration - not exposed to users
	timewarpHost    string
	hasRepo         bool
	allowPrivileged bool
	dnsServer       string
}

// NOTE: 169.254.169.254 is the GCE metadata server, which is also each VM's
// DNS resolver. In a GCB step, metadata.google.internal instead resolves to
// GCB's step metadata server on the cloudbuild network, which serves no DNS.
// See https://cloud.google.com/compute/docs/internal-dns.
const metadataIP = "169.254.169.254"

// NewPlanner creates a new GCB planner with the given configuration
func NewPlanner(config PlannerConfig) *Planner {
	return &Planner{
		serviceAccount:  config.ServiceAccount,
		timewarpHost:    "localhost:8080", // Internal default
		hasRepo:         false,            // Repository needs to be cloned in container
		allowPrivileged: config.AllowPrivileged,
		dnsServer:       cmp.Or(config.DNSServer, metadataIP),
	}
}

// PlannerConfig contains configuration for the GCB planner
type PlannerConfig struct {
	ServiceAccount  string
	AllowPrivileged bool
	DNSServer       string // the one resolver proxy builds may reach
}

// GeneratePlan implements Planner[*Plan]
func (p *Planner) GeneratePlan(ctx context.Context, input rebuild.Input, opts build.PlanOptions) (*Plan, error) {
	// Generate rebuild instructions from the strategy
	buildEnv := rebuild.BuildEnv{
		TimewarpHost: p.timewarpHost,
		HasRepo:      p.hasRepo,
	}
	instructions, err := input.Strategy.GenerateFor(input.Target, buildEnv)
	if err != nil {
		return nil, errors.Wrap(err, "failed to generate rebuild instructions")
	}
	// Generate Dockerfile
	dockerfile, err := p.generateDockerfile(instructions, input, opts)
	if err != nil {
		return nil, errors.Wrap(err, "failed to generate Dockerfile")
	}
	os := build.DetectOS(opts.Resources.BaseImageConfig.SelectFor(input, instructions.Requires))
	// Generate Cloud Build steps
	steps, err := p.generateSteps(input.Target, dockerfile, instructions.Requires, os, opts)
	if err != nil {
		return nil, errors.Wrap(err, "failed to generate Cloud Build steps")
	}
	plan := &Plan{
		Steps:      steps,
		Dockerfile: dockerfile,
	}
	// Layers only serve the timing step's extraction.
	if opts.RecordTimings {
		plan.Layers = dockerfileLayers(instructions.Deps != "")
	}
	return plan, nil
}

// generateDockerfile creates a Dockerfile from rebuild instructions and options using templates
func (p *Planner) generateDockerfile(instructions rebuild.Instructions, input rebuild.Input, opts build.PlanOptions) (string, error) {
	// Select base image using the configured selection logic
	baseImage := opts.Resources.BaseImageConfig.SelectFor(input, instructions.Requires)
	// Detect OS and get package manager commands
	os := build.DetectOS(baseImage)
	pkgMgr := build.GetPackageManagerCommands(os)
	// Convert tool URLs and determine auth requirements
	timewarpURL, timewarpAuth, err := p.getToolURL(build.TimewarpTool, opts)
	if err != nil {
		return "", errors.Wrap(err, "failed to process timewarp URL")
	}
	// Create template args using converted URLs and prebuild config
	args := gcbContainerArgs{
		Instructions:   instructions,
		BaseImage:      baseImage,
		OS:             os,
		PackageManager: pkgMgr,
		UseTimewarp:    opts.UseTimewarp,
		TimewarpURL:    timewarpURL,
		TimewarpAuth:   timewarpAuth,
	}
	if opts.UseNetworkProxy {
		args.CertEnvVars = proxyCertEnvVars
		args.CertDir, args.CertBundle = proxyCertPaths(os)
	}
	var buf bytes.Buffer
	if err := gcbDockerfileTpl.Execute(&buf, args); err != nil {
		return "", errors.Wrap(err, "failed to execute Dockerfile template")
	}
	return buf.String(), nil
}

// getToolURL extracts the URL and auth requirements for a given tool
func (p *Planner) getToolURL(toolType build.ToolType, opts build.PlanOptions) (toolURL string, needsAuth bool, err error) {
	originalURL, exists := opts.Resources.ToolURLs[toolType]
	if !exists {
		return "", false, nil
	}
	convertedURL, err := build.ConvertURLForRuntime(originalURL)
	if err != nil {
		return "", false, errors.Wrapf(err, "failed to convert URL for %s", toolType)
	}
	needsAuth = build.NeedsAuth(originalURL, opts.Resources.ToolAuthRequired)
	return convertedURL, needsAuth, nil
}

// runExitSentinel returns the allowed run-failure exit code, zero when
// timings are not recorded so those plans keep today's abort-on-failure step.
// The sentinel exits with stderr closed so its own trace does not follow the
// container's last traced command in the log.
func runExitSentinel(opts build.PlanOptions) int {
	if opts.RecordTimings {
		return runFailureExitCode
	}
	return 0
}

// generateSteps creates the Cloud Build steps using remote rebuild patterns
func (p *Planner) generateSteps(target rebuild.Target, dockerfile string, reqs rebuild.RequiredEnv, os build.OS, opts build.PlanOptions) ([]*cloudbuild.BuildStep, error) {
	var steps []*cloudbuild.BuildStep
	// Main build step - either standard or proxy-enabled
	buildScript, err := p.generateRemoteBuildScript(target, dockerfile, reqs, os, opts)
	if err != nil {
		return nil, errors.Wrap(err, "failed to generate remote build script")
	}
	buildStep := &cloudbuild.BuildStep{
		Name:   "gcr.io/cloud-builders/docker",
		Script: buildScript,
	}
	if sentinel := runExitSentinel(opts); sentinel != 0 {
		buildStep.AllowExitCodes = []int64{int64(sentinel)}
	}
	steps = append(steps, buildStep)
	// Timing observation step: reads clocks the build's log stream cannot
	// affect. Placed before extract so it also observes builds whose docker
	// run exited with the allowed sentinel: the image and exited container
	// hold complete clocks. The executor reports the sentinel as a failure even
	// if extract succeeds on a file left by the failed run. Any other main-step
	// exit still aborts the build here, leaving no record.
	// NOTE: No -e and || true throughout so a flaking inspect cannot fail a
	// successful rebuild.
	// NOTE: The proxied daemon forwards to the step-shared docker socket, so
	// the inspected container and image are visible here in proxy mode too.
	if opts.RecordTimings {
		steps = append(steps, &cloudbuild.BuildStep{
			Id:   timingStepID,
			Name: "gcr.io/cloud-builders/docker",
			Script: strings.Join([]string{
				"set -ux",
				`docker inspect container -f '{{.State.StartedAt}} {{.State.FinishedAt}}' || true`,
				`docker inspect container -f 'exit={{.State.ExitCode}}' || true`,
				`docker history --human=false --format '{{json .}}' img || true`,
			}, "\n"),
		})
	}
	// Extract artifacts from container
	extractStep := &cloudbuild.BuildStep{
		Name: "gcr.io/cloud-builders/docker",
		Args: []string{"cp", "container:" + path.Join("/out", target.Artifact), path.Join("/workspace", target.Artifact)},
	}
	steps = append(steps, extractStep)
	// Save container image if requested
	if opts.SaveContainerImage {
		saveStep := &cloudbuild.BuildStep{
			Name:   "gcr.io/cloud-builders/docker",
			Script: "docker save img | gzip > /workspace/image.tgz",
		}
		steps = append(steps, saveStep)
	}
	// Export post-build container if requested
	if opts.SavePostBuildContainer {
		exportStep := &cloudbuild.BuildStep{
			Name:   "gcr.io/cloud-builders/docker",
			Script: "docker commit container container-postbuild && docker save container-postbuild | gzip > /workspace/image_postbuild.tgz && docker rmi container-postbuild",
		}
		steps = append(steps, exportStep)
	}
	// Upload assets
	uploadScript, err := p.generateAssetUploadScript(target, opts)
	if err != nil {
		return nil, errors.Wrap(err, "failed to generate asset upload script")
	}
	uploadStep := &cloudbuild.BuildStep{
		Name:   "gcr.io/cloud-builders/docker",
		Script: uploadScript,
	}
	steps = append(steps, uploadStep)
	return steps, nil
}

// generateRemoteBuildScript creates the build script for remote rebuild mode
func (p *Planner) generateRemoteBuildScript(target rebuild.Target, dockerfile string, reqs rebuild.RequiredEnv, os build.OS, opts build.PlanOptions) (string, error) {
	if opts.UseNetworkProxy {
		return p.generateProxyBuildScript(target, dockerfile, reqs, os, opts)
	}
	return p.generateStandardBuildScript(target, dockerfile, reqs, opts)
}

// generateStandardBuildScript creates a standard build script without proxy
func (p *Planner) generateStandardBuildScript(target rebuild.Target, dockerfile string, reqs rebuild.RequiredEnv, opts build.PlanOptions) (string, error) {
	_, serviceAccountEmail := path.Split(p.serviceAccount)
	_, timewarpAuth, err := p.getToolURL(build.TimewarpTool, opts)
	if err != nil {
		return "", errors.Wrap(err, "failed to process timewarp URL")
	}
	tetragonSysgraphURL, tetragonSysgraphAuth, err := p.getToolURL(build.TetragonSysgraphTool, opts)
	if err != nil {
		return "", errors.Wrap(err, "failed to process tetragon_sysgraph URL")
	}
	var privileged bool
	if reqs.Privileged {
		if p.allowPrivileged {
			privileged = true
		} else {
			log.Println("Warning: instructions requested privileged execution but this planner does not allow privileged builds.")
		}
	}
	var syscallPolicies []string
	if opts.UseSyscallMonitor {
		syscallPolicies, err = renderTetragonPolicies(tetragonSysgraphURL != "", false)
		if err != nil {
			return "", errors.Wrap(err, "failed to render syscall policies")
		}
	}
	var buf bytes.Buffer
	if err := gcbStandardBuildTpl.Execute(&buf, map[string]any{
		"TargetStr":            fmt.Sprintf("%+v", target),
		"Dockerfile":           dockerfile,
		"Privileged":           privileged,
		"UseSyscallMonitor":    opts.UseSyscallMonitor,
		"SyscallPolicies":      syscallPolicies,
		"TimewarpAuth":         timewarpAuth,
		"ServiceAccountEmail":  serviceAccountEmail,
		"TetragonSysgraphURL":  tetragonSysgraphURL,
		"TetragonSysgraphAuth": tetragonSysgraphAuth,
		"RunExitCode":          runExitSentinel(opts),
	}); err != nil {
		return "", errors.Wrap(err, "failed to execute standard build template")
	}
	return buf.String(), nil
}

// generateProxyBuildScript creates a proxy-enabled build script
func (p *Planner) generateProxyBuildScript(target rebuild.Target, dockerfile string, reqs rebuild.RequiredEnv, os build.OS, opts build.PlanOptions) (string, error) {
	_, serviceAccountEmail := path.Split(p.serviceAccount)
	proxyURL, proxyAuth, err := p.getToolURL(build.ProxyTool, opts)
	if err != nil {
		return "", errors.Wrap(err, "failed to process proxy URL")
	}
	_, timewarpAuth, err := p.getToolURL(build.TimewarpTool, opts)
	if err != nil {
		return "", errors.Wrap(err, "failed to process timewarp URL")
	}
	tetragonSysgraphURL, tetragonSysgraphAuth, err := p.getToolURL(build.TetragonSysgraphTool, opts)
	if err != nil {
		return "", errors.Wrap(err, "failed to process tetragon_sysgraph URL")
	}
	var privileged bool
	if reqs.Privileged {
		if p.allowPrivileged {
			privileged = true
		} else {
			log.Println("Warning: instructions requested privileged execution but this planner does not allow privileged builds.")
		}
	}
	var syscallPolicies []string
	if opts.UseSyscallMonitor {
		syscallPolicies, err = renderTetragonPolicies(tetragonSysgraphURL != "", true)
		if err != nil {
			return "", errors.Wrap(err, "failed to render syscall policies")
		}
	}
	certDir, _ := proxyCertPaths(os)
	var buf bytes.Buffer
	if err := gcbProxyBuildTpl.Execute(&buf, map[string]any{
		"TargetStr":            fmt.Sprintf("%+v", target),
		"Dockerfile":           dockerfile,
		"Privileged":           privileged,
		"UseSyscallMonitor":    opts.UseSyscallMonitor,
		"SyscallPolicies":      syscallPolicies,
		"TimewarpAuth":         timewarpAuth,
		"ProxyURL":             proxyURL,
		"ProxyAuth":            proxyAuth,
		"ServiceAccountEmail":  serviceAccountEmail,
		"User":                 "proxyu",
		"DNSServer":            p.dnsServer,
		"HTTPPort":             "3128",
		"TLSPort":              "3129",
		"DNSPort":              "3153",
		"CtrlPort":             "3127",
		"CertEnvVars":          proxyCertEnvVars,
		"CertPath":             path.Join(certDir, "proxy.crt"),
		"TetragonSysgraphURL":  tetragonSysgraphURL,
		"TetragonSysgraphAuth": tetragonSysgraphAuth,
		"RunExitCode":          runExitSentinel(opts),
	}); err != nil {
		return "", errors.Wrap(err, "failed to execute proxy build template")
	}
	return buf.String(), nil
}

// generateAssetUploadScript creates the script for uploading assets
func (p *Planner) generateAssetUploadScript(target rebuild.Target, opts build.PlanOptions) (string, error) {
	var uploads []upload
	// Add uploads for each asset if asset store is configured
	if opts.Resources.AssetStore != nil {
		assetTypes := []rebuild.AssetType{
			rebuild.RebuildAsset,
		}
		if opts.SaveContainerImage {
			assetTypes = append(assetTypes, rebuild.ContainerImageAsset)
		}
		if opts.UseSyscallMonitor {
			if _, exists := opts.Resources.ToolURLs[build.TetragonSysgraphTool]; exists {
				assetTypes = append(assetTypes, rebuild.SysgraphAsset)
			} else {
				assetTypes = append(assetTypes, rebuild.TetragonLogAsset)
			}
		}
		if opts.UseNetworkProxy {
			assetTypes = append(assetTypes, rebuild.ProxyNetlogAsset)
		}
		if opts.SavePostBuildContainer {
			assetTypes = append(assetTypes, rebuild.PostBuildContainerAsset)
		}
		for _, assetType := range assetTypes {
			url := opts.Resources.AssetStore.URL(assetType.For(target))
			if url == nil {
				return "", errors.Errorf("no valid upload path for %s", assetType)
			}
			switch assetType {
			case rebuild.ContainerImageAsset:
				uploads = append(uploads, upload{
					From: "/workspace/image.tgz",
					To:   url.String(),
				})
			case rebuild.RebuildAsset:
				uploads = append(uploads, upload{
					From: path.Join("/workspace", target.Artifact),
					To:   url.String(),
				})
			case rebuild.TetragonLogAsset:
				uploads = append(uploads, upload{
					From: "/workspace/tetragon.jsonl",
					To:   url.String(),
				})
			case rebuild.ProxyNetlogAsset:
				uploads = append(uploads, upload{
					From: "/workspace/netlog.json",
					To:   url.String(),
				})
			case rebuild.SysgraphAsset:
				uploads = append(uploads, upload{
					From: "/workspace/sysgraph.zip",
					To:   url.String(),
				})
			case rebuild.PostBuildContainerAsset:
				uploads = append(uploads, upload{
					From: "/workspace/image_postbuild.tgz",
					To:   url.String(),
				})
			}
		}
	}
	_, serviceAccountEmail := path.Split(p.serviceAccount)
	var buf bytes.Buffer
	gsutilURL, gsutilAuth, err := p.getToolURL(build.GSUtilTool, opts)
	if err != nil {
		return "", errors.Wrap(err, "failed to process timewarp URL")
	}
	if err := gcbAssetUploadTpl.Execute(&buf, map[string]any{
		"GSUtilURL":           gsutilURL,
		"GSUtilAuth":          gsutilAuth,
		"ServiceAccountEmail": serviceAccountEmail,
		"Uploads":             uploads,
	}); err != nil {
		return "", errors.Wrap(err, "failed to execute asset upload template")
	}
	return buf.String(), nil
}

// gcbAssetUploadTpl for asset upload script
var gcbAssetUploadTpl = template.Must(
	template.New("gcb asset upload").Parse(
		textwrap.Dedent(`
			set -eux
			{{- if .GSUtilAuth}}
			curl -H Metadata-Flavor:Google http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/{{.ServiceAccountEmail}}/token | sed -nE 's/.*"access_token": *"([^"]+)".*/\1/p' > /tmp/token
			(printf "Authorization: Bearer "; cat /tmp/token) > /tmp/auth_header
			{{- end}}
			curl -f {{if .GSUtilAuth}}-H @/tmp/auth_header {{end}}{{.GSUtilURL}} > gsutil_writeonly
			chmod +x gsutil_writeonly
			{{- range .Uploads}}
			./gsutil_writeonly cp {{.From}} {{.To}}
			{{- end}}
			`)[1:], // remove leading newline
	))
