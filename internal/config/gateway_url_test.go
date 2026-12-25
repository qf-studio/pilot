package config

import (
	"testing"

	"github.com/qf-studio/pilot/internal/gateway"
)

// TestGatewayURL: a bind-all host becomes 127.0.0.1, an IPv6 host gets
// brackets, and each other host stays (GH-7266).
func TestGatewayURL(t *testing.T) {
	tests := []struct {
		name    string
		gateway *gateway.Config
		want    string
	}{
		{"nil gateway", nil, "http://127.0.0.1:9090"},
		{"0.0.0.0", &gateway.Config{Host: "0.0.0.0", Port: 9345}, "http://127.0.0.1:9345"},
		{"::", &gateway.Config{Host: "::", Port: 9345}, "http://127.0.0.1:9345"},
		{"[::]", &gateway.Config{Host: "[::]", Port: 9345}, "http://127.0.0.1:9345"},
		{"empty host", &gateway.Config{Host: "", Port: 9345}, "http://127.0.0.1:9345"},
		{"loopback IPv6", &gateway.Config{Host: "::1", Port: 9345}, "http://[::1]:9345"},
		{"loopback IPv6 with brackets", &gateway.Config{Host: "[::1]", Port: 9345}, "http://[::1]:9345"},
		{"loopback IPv4", &gateway.Config{Host: "127.0.0.1", Port: 9345}, "http://127.0.0.1:9345"},
		{"host name", &gateway.Config{Host: "daemon.example.test", Port: 9345}, "http://daemon.example.test:9345"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{Gateway: tt.gateway}
			if got := c.GatewayURL(); got != tt.want {
				t.Errorf("GatewayURL() = %q, want %q", got, tt.want)
			}
		})
	}
}
