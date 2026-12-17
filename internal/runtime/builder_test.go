package runtime

import (
	"testing"

	"github.com/Srinidhi444/Reverse-Proxy/internal/config"
)

func TestBuildUsesNonSensitiveEndpointIDs(t *testing.T) {
	cfg := &config.Config{
		Server: config.ServerConfig{
			Address:      ":8080",
			ReadTimeout:  "1s",
			WriteTimeout: "1s",
			IdleTimeout:  "1s",
		},
		Services: map[string]config.ServiceConfig{
			"catalog": {
				LoadBalancer: string(config.RoundRobin),
				Endpoints: []config.EndpointConfig{
					{URL: "http://localhost:3001/?token=private"},
					{URL: "http://localhost:3002/"},
				},
			},
		},
		Routes: []config.RouteConfig{
			{Path: "/", Match: "prefix", Service: "catalog"},
		},
	}

	rt, err := Build(cfg)
	if err != nil {
		t.Fatalf("build runtime: %v", err)
	}
	defer rt.CloseIdleConnections()

	endpoints := rt.Services["catalog"].Endpoints
	if got, want := endpoints[0].ID, "catalog:1"; got != want {
		t.Errorf("first endpoint ID = %q; want %q", got, want)
	}
	if got, want := endpoints[1].ID, "catalog:2"; got != want {
		t.Errorf("second endpoint ID = %q; want %q", got, want)
	}
}
