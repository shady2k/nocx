package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/proc"
)

type claudeModel struct {
	Value                 string   `json:"value"`
	ResolvedModel         string   `json:"resolvedModel"`
	DisplayName           string   `json:"displayName"`
	Description           string   `json:"description"`
	SupportsEffort        bool     `json:"supportsEffort"`
	SupportedEffortLevels []string `json:"supportedEffortLevels"`
	SupportsFastMode      bool     `json:"supportsFastMode"`
	SupportsAdaptiveThink bool     `json:"supportsAdaptiveThinking"`
	SupportsAutoMode      bool     `json:"supportsAutoMode"`
	SupportsThinkingOff   bool     `json:"supportsThinkingOff"`
}

func (m claudeModel) id() string {
	if m.ResolvedModel != "" {
		return m.ResolvedModel
	}
	return m.Value
}

func (m claudeModel) catalogue() harness.Model {
	name := m.DisplayName
	if name == "" {
		name = m.id()
	}
	return harness.Model{ID: m.id(), Name: name}
}

func (m claudeModel) offers(identifier string) bool {
	if identifier == "" {
		return false
	}
	return m.Value == identifier || m.ResolvedModel == identifier
}

type claudeAuthStatus struct {
	LoggedIn   bool   `json:"loggedIn"`
	AuthMethod string `json:"authMethod"`
}

func probeVersion(ctx context.Context, setup probeEnvironment) error {
	cmd := exec.CommandContext(ctx, setup.executable, "--version") //nolint:gosec // resolved Claude executable, direct argv
	cmd.Env, cmd.Dir = setup.env, setup.dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("claude --version failed: %w", err)
	}
	if strings.TrimSpace(string(output)) == "" {
		return errors.New("claude --version printed nothing")
	}
	return nil
}

func queryAuthStatus(ctx context.Context, setup probeEnvironment) (claudeAuthStatus, error) {
	cmd := exec.CommandContext(ctx, setup.executable, "auth", "status", "--json") //nolint:gosec // resolved Claude executable, direct argv
	cmd.Env, cmd.Dir = setup.env, setup.dir
	var stdout, stderr boundedBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	var status claudeAuthStatus
	decodeErr := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &status)
	if decodeErr != nil {
		if ctx.Err() != nil {
			return claudeAuthStatus{}, ctx.Err()
		}
		return claudeAuthStatus{}, fmt.Errorf("claude auth status did not answer JSON: %w (stderr %.300s)", errors.Join(runErr, decodeErr), stderr.String())
	}
	return status, nil
}

func querySnapshot(ctx context.Context, setup probeEnvironment) (probeSnapshot, error) {
	status, err := queryAuthStatus(ctx, setup)
	if err != nil {
		return probeSnapshot{}, err
	}
	models, err := queryCatalogue(ctx, setup)
	if err != nil {
		return probeSnapshot{}, err
	}
	return probeSnapshot{loggedIn: status.LoggedIn, authMethod: status.AuthMethod, models: models}, nil
}

func queryCatalogue(ctx context.Context, setup probeEnvironment) ([]claudeModel, error) {
	temp, err := os.MkdirTemp("", "nocx-claude-cat-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	home := filepath.Join(temp, "home")
	config := filepath.Join(temp, "config")
	work := filepath.Join(temp, "work")
	for _, dir := range []string{home, config, work} {
		if err = os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	mcpPath := filepath.Join(temp, "mcp.json")
	if err = os.WriteFile(mcpPath, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		return nil, err
	}
	env := slices.Clone(setup.env)
	env = setEnvOverride(env, "HOME="+home)
	env = setEnvOverride(env, "CLAUDE_CONFIG_DIR="+config)
	env = setEnvOverride(env, "DISABLE_AUTOUPDATER=1")
	env = setEnvOverride(env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	argv := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--tools", "",
		"--strict-mcp-config",
		"--mcp-config", mcpPath,
		"--setting-sources", "",
		"--allowedTools", "mcp__nocx__*",
	}
	cmd := exec.CommandContext(ctx, setup.executable, argv...) //nolint:gosec // resolved Claude executable, direct argv
	cmd.Env, cmd.Dir = env, work
	proc.InOwnGroup(cmd)
	cmd.Cancel = func() error { return proc.KillGroupImmediately(cmd) }
	cmd.WaitDelay = time.Second
	var stderr boundedBuffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		_ = stdin.Close()
		_ = proc.KillGroupImmediately(cmd)
		_ = cmd.Wait()
	}()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	writeControl := func(requestID, subtype string, extra map[string]any) error {
		request := map[string]any{"subtype": subtype}
		for key, value := range extra {
			request[key] = value
		}
		raw, marshalErr := json.Marshal(map[string]any{
			"type":       "control_request",
			"request_id": requestID,
			"request":    request,
		})
		if marshalErr != nil {
			return marshalErr
		}
		_, writeErr := stdin.Write(append(raw, '\n'))
		return writeErr
	}
	readResponse := func(requestID string) (json.RawMessage, error) {
		for scanner.Scan() {
			var line struct {
				Type     string          `json:"type"`
				Response json.RawMessage `json:"response"`
			}
			if err = json.Unmarshal(scanner.Bytes(), &line); err != nil {
				return nil, err
			}
			if line.Type != "control_response" {
				continue
			}
			var envelope struct {
				Subtype   string          `json:"subtype"`
				RequestID string          `json:"request_id"`
				ErrorCode string          `json:"error_code"`
				Response  json.RawMessage `json:"response"`
			}
			if err = json.Unmarshal(line.Response, &envelope); err != nil {
				return nil, err
			}
			if envelope.RequestID != requestID {
				continue
			}
			if envelope.Subtype != "success" {
				return nil, fmt.Errorf("claude control %s failed: %s %s", requestID, envelope.Subtype, envelope.ErrorCode)
			}
			return envelope.Response, nil
		}
		if err = scanner.Err(); err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("claude catalogue ended before answering %s: %.300s", requestID, stderr.String())
	}
	if err = writeControl("nocx-initialize", "initialize", map[string]any{"hooks": map[string]any{}}); err != nil {
		return nil, err
	}
	initRaw, err := readResponse("nocx-initialize")
	if err != nil {
		return nil, err
	}
	var initPayload struct {
		Models []claudeModel `json:"models"`
	}
	if err = json.Unmarshal(initRaw, &initPayload); err != nil {
		return nil, err
	}
	if err = writeControl("nocx-list-models", "list_models", nil); err != nil {
		return nil, err
	}
	listRaw, err := readResponse("nocx-list-models")
	if err != nil {
		return nil, err
	}
	var listPayload struct {
		Models []claudeModel `json:"models"`
	}
	if err = json.Unmarshal(listRaw, &listPayload); err != nil {
		return nil, err
	}
	models := initPayload.Models
	if len(models) == 0 {
		models = listPayload.Models
	}
	if len(initPayload.Models) > 0 && len(listPayload.Models) > 0 && !sameModelValues(initPayload.Models, listPayload.Models) {
		return nil, fmt.Errorf("claude's initialize and list_models catalogues disagree")
	}
	if len(models) == 0 {
		return nil, errors.New("claude reported no models")
	}
	return models, nil
}

func sameModelValues(a, b []claudeModel) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Value != b[i].Value || a[i].ResolvedModel != b[i].ResolvedModel {
			return false
		}
	}
	return true
}

type boundedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.limit == 0 {
		b.limit = 16 << 10
	}
	remaining := b.limit - b.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = b.Buffer.Write(p[:remaining])
		} else {
			_, _ = b.Buffer.Write(p)
		}
	}
	return len(p), nil
}
