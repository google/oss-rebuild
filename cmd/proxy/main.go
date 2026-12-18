// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

// Package main defines an HTTP(S) proxy.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/oss-rebuild/pkg/proxy/cert"
	"github.com/google/oss-rebuild/pkg/proxy/docker"
	"github.com/google/oss-rebuild/pkg/proxy/policy"
	"github.com/google/oss-rebuild/pkg/proxy/proxy"
)

var (
	verbose                    = flag.Bool("verbose", true, "whether to output log events for each request")
	httpProxyAddr              = flag.String("http_addr", "localhost:3128", "address for HTTP proxy")
	tlsProxyAddr               = flag.String("tls_addr", "localhost:3129", "address for TLS proxy")
	dnsProxyAddr               = flag.String("dns_addr", "", "if provided, address for UDP/TCP DNS proxy")
	dnsUpstream                = flag.String("dns_upstream", "", "if provided, upstream DNS server host:port (defaults to 8.8.8.8:53 when -dns_addr is set)")
	ctrlAddr                   = flag.String("ctrl_addr", "localhost:3127", "address for administrative endpoint")
	dockerAddr                 = flag.String("docker_addr", "", "address for docker proxy endpoint in the format host:port or tcp://host:port for tcp, or unix:///file for unix domain sockets.")
	dockerHost                 = flag.String("docker_host", "", "if provided, docker endpoint URL to proxy (unix://, tcp://, http://, https://), overriding -docker_socket")
	dockerSocket               = flag.String("docker_socket", "/var/run/docker.sock", "path to the docker socket")
	dockerNetwork              = flag.String("docker_network", "", "if provided, the docker network to use for all proxied containers")
	dockerEnvVars              = flag.String("docker_env_vars", "", "comma-separated key-value pair env vars to patch into containers")
	dockerTruststoreEnvVars    = flag.String("docker_truststore_env_vars", "", "comma-separated env vars to populate with the proxy cert and patch into containers")
	dockerJavaTruststoreEnvVar = flag.Bool("docker_java_truststore", false, "whether to patch containers with Java proxy cert truststore file and env var")
	dockerBazelTruststore      = flag.Bool("docker_bazel_truststore", false, "whether to patch containers with global .bazelrc file pointing to the Java proxy cert truststore")
	dockerProxySocket          = flag.Bool("docker_recursive_proxy", false, "whether to patch containers with a unix domain socket which proxies docker requests from created containers")
	dockerCustomFiles          = flag.String("docker_custom_files", "", "JSON string mapping path to CustomFile. Content must be Base64 encoded because it is unmarshaled into a Go []byte.")
	policyMode                 = flag.String("policy_mode", "disabled", "mode to run the proxy in. Options: disabled, enforce")
	policyFile                 = flag.String("policy_file", "", "path to a json file specifying the policy to apply to the proxy")
)

func main() {
	flag.Parse()

	// Configure ephemeral CA for proxy.
	ca := cert.GenerateCA()
	proxy.ConfigureGoproxyCA(ca)

	// Create and configure proxy server.
	if *verbose {
		log.Printf("Server starting up! - configured to listen on http interface %s and https interface %s", *httpProxyAddr, *tlsProxyAddr)
	}
	p := proxy.NewTransparentProxyServer(*verbose)
	policy.RegisterRule("URLMatchRule", func() policy.Rule { return &policy.URLMatchRule{} })
	var pl policy.Policy
	if *policyFile != "" {
		content, err := os.ReadFile(*policyFile)
		if err != nil {
			log.Fatalf("Error reading policy file: %v", err)
		}
		err = json.Unmarshal(content, &pl)
		if err != nil {
			log.Fatalf("Error unmarshaling policy file content: %v", err)
		}
	}
	upstreamDNS := *dnsUpstream
	if *dnsProxyAddr != "" {
		upstreamDNS = cmp.Or(upstreamDNS, proxy.DefaultDNSUpstream)
	}
	proxyService := proxy.NewTransparentProxyService(p, ca, proxy.PolicyMode(*policyMode), proxy.TransparentProxyServiceOpts{
		Policy:      &pl,
		UpstreamDNS: upstreamDNS,
	})
	proxyService.Proxy.OnRequest().DoFunc(proxyService.ApplyNetworkPolicy)
	// Administrative endpoint.
	go proxyService.ServeAdmin(*ctrlAddr)
	// Start proxy server endpoints.
	go proxyService.ProxyTLS(*tlsProxyAddr)
	go proxyService.ProxyHTTP(*httpProxyAddr)
	if *dnsProxyAddr != "" {
		go proxyService.ProxyDNS(*dnsProxyAddr)
	}
	if len(*dockerAddr) > 0 {
		var envVars, truststoreEnvVars []string
		if *dockerEnvVars != "" {
			envVars = strings.Split(*dockerEnvVars, ",")
		}
		if *dockerTruststoreEnvVars != "" {
			truststoreEnvVars = strings.Split(*dockerTruststoreEnvVars, ",")
		}
		var customFiles map[string]docker.CustomFile
		if *dockerCustomFiles != "" {
			if err := json.Unmarshal([]byte(*dockerCustomFiles), &customFiles); err != nil {
				log.Fatalf("Error parsing docker_custom_files: %v", err)
			}
		}
		ctp, err := docker.NewContainerTruststorePatcher(*ca.Leaf, docker.ContainerTruststorePatcherOpts{
			EnvVars:              envVars,
			TruststoreEnvVars:    truststoreEnvVars,
			JavaTruststoreEnvVar: *dockerJavaTruststoreEnvVar,
			BazelTruststore:      *dockerBazelTruststore,
			CustomFiles:          customFiles,
			RecursiveProxy:       *dockerProxySocket,
			NetworkOverride:      *dockerNetwork,
		})
		if err != nil {
			log.Fatalf("creating docker patcher: %v", err)
		}
		go ctp.Proxy(*dockerAddr, cmp.Or(*dockerHost, *dockerSocket))
	}

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGTERM, syscall.SIGINT)
	sig := <-sigChan

	log.Printf("Received signal: %v. Attempting graceful shutdown...", sig)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*10)
	defer cancel()
	if err := proxyService.Shutdown(ctx); err != nil {
		log.Fatalf("Error shutting down proxy: %v", err)
	} else {
		log.Printf("Successfully shutdown network proxy")
	}
}
