// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package vr_pan

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
)

var (
	kindnames          = []string{"paloalto_panos", "vr-pan", "vr-paloalto_panos"}
	defaultCredentials = clabnodes.NewCredentials("admin", "Admin@123")

	InterfaceRegexp = regexp.MustCompile(`Ethernet1/(?P<port>\d+)`)
	InterfaceOffset = 1
	InterfaceHelp   = "Ethernet1/1 (where X >= 1) or ethX (where X >= 1)"
)

const (
	scrapliPlatformName = "paloalto_panos"
	deviceStateFileName = "device-state.tgz"
)

type panosKeygenResponse struct {
	Status string `xml:"status,attr"`
	Result struct {
		Key string `xml:"key"`
	} `xml:"result"`
}

// Register registers the node in the NodeRegistry.
func Register(r *clabnodes.NodeRegistry) {
	platformAttrs := &clabnodes.PlatformAttrs{
		ScrapliPlatformName: scrapliPlatformName,
	}

	nrea := clabnodes.NewNodeRegistryEntryAttributes(defaultCredentials, nil, platformAttrs)

	r.Register(kindnames, func() clabnodes.Node {
		return new(vrPan)
	}, nrea)
}

type vrPan struct {
	clabnodes.VRNode
}

func (n *vrPan) Init(cfg *clabtypes.NodeConfig, opts ...clabnodes.NodeOption) error {
	// Init VRNode
	n.VRNode = *clabnodes.NewVRNode(n, defaultCredentials, scrapliPlatformName)
	// set virtualization requirement
	n.HostRequirements.VirtRequired = true

	n.Cfg = cfg
	for _, o := range opts {
		o(n)
	}
	// env vars are used to set launch.py arguments in vrnetlab container
	defEnv := map[string]string{
		"USERNAME":           n.Cfg.Credentials.Username,
		"PASSWORD":           n.Cfg.Credentials.Password,
		"CONNECTION_MODE":    clabnodes.VrDefConnMode,
		"QEMU_SMP":           "2",
		"QEMU_MEMORY":        "6144",
		"DOCKER_NET_V4_ADDR": n.Mgmt.IPv4Subnet,
		"DOCKER_NET_V6_ADDR": n.Mgmt.IPv6Subnet,
		"QEMU_CPU":           "qemu64",
	}
	n.Cfg.Env = clabutils.MergeStringMaps(defEnv, n.Cfg.Env)

	// mount config dir to support startup-config functionality
	n.Cfg.Binds = append(
		n.Cfg.Binds,
		fmt.Sprint(path.Join(n.Cfg.LabDir, n.ConfigDirName), ":/config"),
	)

	if n.Cfg.Env["CONNECTION_MODE"] == "macvtap" {
		// mount dev dir to enable macvtap
		n.Cfg.Binds = append(n.Cfg.Binds, "/dev:/dev")
	}

	n.Cfg.Cmd = fmt.Sprintf(
		"--username %s --password %s --hostname %s --connection-mode %s --trace",
		n.Cfg.Credentials.Username,
		n.Cfg.Credentials.Password,
		n.Cfg.ShortName,
		n.Cfg.Env["CONNECTION_MODE"],
	)

	n.InterfaceRegexp = InterfaceRegexp
	n.InterfaceOffset = InterfaceOffset
	n.InterfaceHelp = InterfaceHelp

	return nil
}

// SaveConfig exports the PAN-OS device state archive and writes it to the node config directory.
// The vrnetlab launcher restores this archive when the container next boots.
func (n *vrPan) SaveConfig(ctx context.Context) (*clabnodes.SaveConfigResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	baseURL := "https://" + n.Cfg.LongName
	return savePanosDeviceState(
		ctx,
		clabutils.NewHTTPClient(),
		baseURL,
		n.Cfg.Credentials.Username,
		n.Cfg.Credentials.Password,
		n.Cfg,
		n.ConfigDirName,
	)
}

func savePanosDeviceState(
	ctx context.Context,
	client *http.Client,
	baseURL, username, password string,
	cfg *clabtypes.NodeConfig,
	configDir string,
) (*clabnodes.SaveConfigResult, error) {
	apiKey, err := getPanosAPIKey(ctx, client, baseURL, username, password)
	if err != nil {
		return nil, err
	}

	deviceState, err := exportPanosDeviceState(ctx, client, baseURL, apiKey)
	if err != nil {
		return nil, err
	}

	configDirPath := filepath.Join(cfg.LabDir, configDir)
	if err := os.MkdirAll(configDirPath, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create PAN-OS config directory %q: %w", configDirPath, err)
	}

	return clabnodes.WriteSavedConfig(ctx, cfg, configDir, deviceStateFileName, deviceState)
}

func getPanosAPIKey(
	ctx context.Context,
	client *http.Client,
	baseURL, username, password string,
) (string, error) {
	apiURL, err := panosAPIURL(baseURL)
	if err != nil {
		return "", err
	}

	query := apiURL.Query()
	query.Set("type", "keygen")
	query.Set("user", username)
	query.Set("password", password)
	apiURL.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL.String(), nil)
	if err != nil {
		return "", fmt.Errorf("failed to create PAN-OS API key request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to request PAN-OS API key: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("PAN-OS API key request returned HTTP status %s", resp.Status)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return "", fmt.Errorf("failed to read PAN-OS API key response: %w", err)
	}

	var keygenResp panosKeygenResponse
	if err := xml.Unmarshal(body, &keygenResp); err != nil {
		return "", fmt.Errorf("failed to parse PAN-OS API key response: %w", err)
	}
	if !strings.EqualFold(keygenResp.Status, "success") {
		return "", fmt.Errorf("PAN-OS API key request was not successful")
	}
	if strings.TrimSpace(keygenResp.Result.Key) == "" {
		return "", fmt.Errorf("PAN-OS API key response contained no key")
	}

	return strings.TrimSpace(keygenResp.Result.Key), nil
}

func exportPanosDeviceState(
	ctx context.Context,
	client *http.Client,
	baseURL, apiKey string,
) ([]byte, error) {
	apiURL, err := panosAPIURL(baseURL)
	if err != nil {
		return nil, err
	}

	query := apiURL.Query()
	query.Set("type", "export")
	query.Set("category", "device-state")
	query.Set("key", apiKey)
	apiURL.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create PAN-OS device state request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to export PAN-OS device state: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("PAN-OS device state export returned HTTP status %s", resp.Status)
	}

	deviceState, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read PAN-OS device state export: %w", err)
	}
	if len(deviceState) == 0 {
		return nil, fmt.Errorf("PAN-OS device state export was empty")
	}

	return deviceState, nil
}

func panosAPIURL(baseURL string) (*url.URL, error) {
	apiURL, err := url.Parse(strings.TrimRight(baseURL, "/") + "/api/")
	if err != nil {
		return nil, fmt.Errorf("failed to parse PAN-OS API base URL: %w", err)
	}
	if apiURL.Scheme == "" || apiURL.Host == "" {
		return nil, fmt.Errorf("invalid PAN-OS API base URL")
	}

	return apiURL, nil
}
