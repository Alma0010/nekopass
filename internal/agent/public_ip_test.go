package agent

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nekopass/nekopass/internal/ddns"
	pb "github.com/nekopass/nekopass/internal/protocol"
)

type ipRoundTrip func(*http.Request) (*http.Response, error)

func (fn ipRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestGroupDDNSPublicIPWorksWithIndividualDDNS(t *testing.T) {
	state, err := OpenState(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	engine, err := NewEngine(state, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	v6Started := make(chan struct{})
	engine.ddnsClient = func() *ddns.Client {
		v4 := &http.Client{Transport: ipRoundTrip(func(r *http.Request) (*http.Response, error) {
			select {
			case <-v6Started:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("203.0.113.7")), Header: make(http.Header)}, nil
		})}
		v6 := &http.Client{Transport: ipRoundTrip(func(r *http.Request) (*http.Response, error) {
			close(v6Started)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("2001:db8::7")), Header: make(http.Header)}, nil
		})}
		return &ddns.Client{IPv4: v4, IPv6: v6}
	}
	config := &pb.ControlMessage{Node: defaultNodeConfig()}
	config.Node.Enabled = false
	config.Node.ReportGroupPublicIp = true
	config.Node.ReportPublicIp = false
	// Even if a separate single-node DDNS is active, group discovery remains active.
	config.Node.Ddns = &pb.DDNSConfig{Enabled: true, Generation: 1}
	if err = engine.Apply(config); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if report := engine.publicIP.Load(); report != nil {
			if report.Ipv4 != "203.0.113.7" || report.Ipv6 != "2001:db8::7" {
				t.Fatalf("wrong observation: %+v", report)
			}
			config.Node.ReportGroupPublicIp = false
			if err = engine.Apply(config); err != nil {
				t.Fatal(err)
			}
			if engine.publicIP.Load() != nil {
				t.Fatal("group discovery remained enabled")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("group public IP was not reported, or IPv4 blocked IPv6")
}
