package provider

import (
	"errors"
	"fmt"

	"whirlwind/internal/model"
)

func (s *providerSession) runACP() error {
	session, e := s.openACPSession()
	if e != nil {
		return e
	}
	s.mu.Lock()
	s.output.SessionID = session.ID
	s.mu.Unlock()
	if s.hooks.Event != nil {
		s.hooks.Event("whirlwind/session", map[string]any{"session_id": session.ID, "resumed": s.input.SessionID != ""})
	}
	if s.input.CatalogOnly {
		return nil
	}
	if e = s.configureACP(&session); e != nil {
		return e
	}
	if s.input.ReadinessOnly {
		return nil
	}
	var result struct {
		Stop string `json:"stopReason"`
	}
	e = s.rpc.Call(s.ctx, "session/prompt", map[string]any{"sessionId": session.ID, "prompt": []any{map[string]any{"type": "text", "text": s.input.Prompt}}}, &result)
	if s.hooks.Event != nil {
		s.hooks.Event("whirlwind/stop", map[string]string{"stop_reason": result.Stop})
	}
	if e == nil && result.Stop != "end_turn" {
		e = fmt.Errorf("ACP stopped: %s", result.Stop)
	}

	return e
}

func (s *providerSession) configureACP(session *acpSession) error {
	if err := s.setACPModes(session.ID, session.Modes.Available); err != nil {
		return err
	}
	if err := s.setACPModel(session); err != nil {
		return err
	}
	if err := s.setACPThinking(session); err != nil {
		return err
	}
	if err := s.confirmACPModel(*session); err != nil {
		return err
	}
	s.recordACPConfig(session.ConfigOptions, session.Models.Current)
	return nil
}

type acpSessionCapabilities struct {
	Load    bool `json:"loadSession"`
	Session struct {
		Resume *struct{} `json:"resume"`
	} `json:"sessionCapabilities"`
	MCP struct {
		HTTP bool `json:"http"`
		SSE  bool `json:"sse"`
	} `json:"mcpCapabilities"`
}

func (s *providerSession) initializeACP() (acpSessionCapabilities, error) {
	var init struct {
		Version      int                    `json:"protocolVersion"`
		Capabilities acpSessionCapabilities `json:"agentCapabilities"`
	}
	e := s.rpc.Call(s.ctx, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{"fs": map[string]bool{"readTextFile": true, "writeTextFile": !s.input.ReadOnly}, "terminal": !s.input.ReadOnly}, "clientInfo": map[string]any{"name": "whirlwind", "version": "0.1.0"}}, &init)
	if e != nil {
		return acpSessionCapabilities{}, e
	}
	if init.Version != 1 {
		return acpSessionCapabilities{}, fmt.Errorf("unsupported ACP protocol version: %d", init.Version)
	}
	for _, raw := range s.nativeServers {
		if server, ok := raw.(map[string]any); ok {
			kind, _ := server["type"].(string)
			if kind == "http" && !init.Capabilities.MCP.HTTP || kind == "sse" && !init.Capabilities.MCP.SSE {
				return acpSessionCapabilities{}, fmt.Errorf("cursor ACP does not expose required %s MCP transport; reconnect through supported local MCP configuration", kind)
			}
		}
	}
	return init.Capabilities, nil
}

func (s *providerSession) recordACPConfig(options []acpConfigOption, legacyModel string) {
	session := acpSession{ConfigOptions: options}
	session.Models.Current = legacyModel
	catalog, _ := session.modelCatalog()
	s.mu.Lock()
	if catalog.Current != "" {
		s.output.ResolvedModel = catalog.Current
	}
	for _, option := range session.thinkingOptions() {
		if s.input.Thinking == nil || s.input.Thinking.ConfigID == option.ConfigID {
			s.output.EffectiveThinking = &model.ThinkingChoice{ConfigID: option.ConfigID, Value: option.Current}
			break
		}
	}
	metadata := map[string]any{"resolved_model": s.output.ResolvedModel, "effective_thinking": s.output.EffectiveThinking}
	s.mu.Unlock()
	if s.hooks.Event != nil {
		s.hooks.Event("whirlwind/config", metadata)
	}
}

func (s *providerSession) openACPSession() (acpSession, error) {
	var session acpSession
	caps, err := s.initializeACP()
	if err != nil {
		return session, err
	}
	if s.input.SessionID == "" {
		err = s.rpc.Call(s.ctx, "session/new", map[string]any{"cwd": s.input.CWD, "mcpServers": s.mcpServers()}, &session)
	} else {
		session.ID = s.input.SessionID
		params := map[string]any{"sessionId": session.ID, "cwd": s.input.CWD, "mcpServers": s.mcpServers()}
		switch {
		case caps.Session.Resume != nil:
			// ACP resume reconnects without streaming the full stored history.
			err = s.rpc.Call(s.ctx, "session/resume", params, &session)
		case caps.Load:
			s.replaying.Store(true)
			err = s.rpc.Call(s.ctx, "session/load", params, &session)
			s.replaying.Store(false)
			s.mu.Lock()
			s.output.Text = ""
			s.messageID = ""
			s.mu.Unlock()
		default:
			return session, errors.New("unsupported ACP session resume: provider advertises neither session/resume nor session/load")
		}
	}
	if err != nil {
		return session, err
	}
	if session.ID == "" {
		return session, errors.New("ACP returned empty session ID")
	}
	if s.input.SessionID != "" && session.ID != s.input.SessionID {
		return session, errors.New("ACP returned a different session ID when reconnecting")
	}
	return session, nil
}

func (s *providerSession) mcpServers() []any {
	broker := s.brokerMCPServer()
	if s.checkServers == nil && s.nativeServers == nil && broker == nil {
		return []any{}
	}
	servers := append(append([]any{}, s.nativeServers...), s.checkServers...)
	if broker != nil {
		servers = append(servers, broker)
	}
	return servers
}
