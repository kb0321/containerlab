package vr_pan

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
)

func TestSavePanosDeviceState(t *testing.T) {
	const (
		username = "admin"
		password = "secret"
		apiKey   = "test-api-key"
	)
	deviceState := []byte("device state archive")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/" {
			t.Fatalf("request path = %q, want /api/", r.URL.Path)
		}

		switch r.URL.Query().Get("type") {
		case "keygen":
			if r.Method != http.MethodPost {
				t.Errorf("keygen method = %q, want POST", r.Method)
			}
			if r.URL.Query().Get("user") != username {
				t.Errorf("keygen user = %q, want %q", r.URL.Query().Get("user"), username)
			}
			if r.URL.Query().Get("password") != password {
				t.Errorf("keygen password = %q, want %q", r.URL.Query().Get("password"), password)
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte("<response status=\"success\"><result><key>" + apiKey + "</key></result></response>"))
		case "export":
			if r.Method != http.MethodGet {
				t.Errorf("export method = %q, want GET", r.Method)
			}
			if r.URL.Query().Get("category") != "device-state" {
				t.Errorf("export category = %q, want device-state", r.URL.Query().Get("category"))
			}
			if r.URL.Query().Get("key") != apiKey {
				t.Errorf("export key = %q, want %q", r.URL.Query().Get("key"), apiKey)
			}
			_, _ = w.Write(deviceState)
		default:
			t.Errorf("unexpected API request type %q", r.URL.Query().Get("type"))
		}
	}))
	defer server.Close()

	labDir := t.TempDir()
	cfg := &clabtypes.NodeConfig{
		ShortName: "pan",
		LabDir:    labDir,
		Credentials: clabtypes.NodeCredentials{
			Username: username,
			Password: password,
		},
	}

	result, err := savePanosDeviceState(
		context.Background(),
		server.Client(),
		server.URL,
		username,
		password,
		cfg,
		"config",
	)
	if err != nil {
		t.Fatalf("savePanosDeviceState: %v", err)
	}

	wantPath := filepath.Join(labDir, "config", deviceStateFileName)
	if result == nil || result.ConfigPath != wantPath {
		t.Fatalf("ConfigPath = %v, want %q", result, wantPath)
	}
	got, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read device state: %v", err)
	}
	if string(got) != string(deviceState) {
		t.Errorf("device state = %q, want %q", got, deviceState)
	}
}

func TestGetPanosAPIKeyFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	_, err := getPanosAPIKey(context.Background(), server.Client(), server.URL, "admin", "wrong")
	if err == nil {
		t.Fatal("getPanosAPIKey() error = nil, want HTTP status error")
	}
}

func TestPANInterfaceParsing(t *testing.T) {
	tests := map[string]struct {
		endpoints []*clablinks.EndpointVeth
		node      *vrPan
		resultEps []string
	}{
		"alias-parse": {
			endpoints: []*clablinks.EndpointVeth{
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "Ethernet1/1",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "Ethernet1/3",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "Ethernet1/5",
					},
				},
			},
			node: &vrPan{
				VRNode: clabnodes.VRNode{
					DefaultNode: clabnodes.DefaultNode{
						Cfg: &clabtypes.NodeConfig{
							ShortName: "pan",
						},
						InterfaceRegexp: InterfaceRegexp,
						InterfaceOffset: InterfaceOffset,
					},
				},
			},
			resultEps: []string{
				"eth1", "eth3", "eth5",
			},
		},
		"original-parse": {
			endpoints: []*clablinks.EndpointVeth{
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "eth2",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "eth4",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "eth6",
					},
				},
			},
			node: &vrPan{
				VRNode: clabnodes.VRNode{
					DefaultNode: clabnodes.DefaultNode{
						Cfg: &clabtypes.NodeConfig{
							ShortName: "pan",
						},
						InterfaceRegexp: InterfaceRegexp,
						InterfaceOffset: InterfaceOffset,
					},
				},
			},
			resultEps: []string{
				"eth2", "eth4", "eth6",
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(tt *testing.T) {
			foundError := false
			tc.node.OverwriteNode = tc.node
			tc.node.InterfaceMappedPrefix = "eth"
			tc.node.FirstDataIfIndex = 1
			for _, ep := range tc.endpoints {
				gotEndpointErr := tc.node.AddEndpoint(ep)
				if gotEndpointErr != nil {
					foundError = true
					t.Errorf("got error for endpoint %+v", gotEndpointErr)
				}
			}

			if !foundError {
				gotCheckErr := tc.node.CheckInterfaceName()
				if gotCheckErr != nil {
					foundError = true
					t.Errorf("got error for check %+v", gotCheckErr)
				}

				if !foundError {
					for idx, ep := range tc.node.Endpoints {
						if ep.GetIfaceName() != tc.resultEps[idx] {
							t.Errorf("got wrong mapped endpoint %q (%q), want %q",
								ep.GetIfaceName(), ep.GetIfaceAlias(), tc.resultEps[idx])
						}
					}
				}
			}
		})
	}
}
