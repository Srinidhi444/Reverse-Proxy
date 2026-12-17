package config

import (
	"strings"
	"testing"
)

func TestValidateDoesNotExposeEndpointCredentials(t *testing.T) {
	cfg := &Config{
		Server: ServerConfig{
			Address:      ":8080",
			ReadTimeout:  "1s",
			WriteTimeout: "1s",
			IdleTimeout:  "1s",
		},
		Services: map[string]ServiceConfig{
			"catalog": {
				LoadBalancer: string(RoundRobin),
				Endpoints: []EndpointConfig{
					{URL: "http://user:private-password@localhost:3001"},
				},
			},
		},
		Routes: []RouteConfig{
			{Path: "/", Match: "prefix", Service: "catalog"},
		},
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() error = nil; want invalid URL error")
	}
	if strings.Contains(err.Error(), "private-password") {
		t.Fatal("validation error exposed endpoint credentials")
	}
}

func TestExampleConfigurationLoadsAndValidates(t *testing.T) {
	cfg, err := Load("../../examples/gale.yaml")
	if err != nil {
		t.Fatalf("load example configuration: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate example configuration: %v", err)
	}
}
