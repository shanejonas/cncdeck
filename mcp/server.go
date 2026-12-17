// Package mcp implements a Model Context Protocol (JSON-RPC 2.0) server for CNCdeck.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"cncdeck/carvera"
)

const (
	protocolVersionCurrent  = "2025-03-26"
	protocolVersionFallback = "2024-11-05"

	maxRPCBodyBytes = 16 << 20 // 16 MiB per JSON-RPC message

	rpcErrParse          = -32700
	rpcErrInvalidRequest = -32600
	rpcErrMethodNotFound = -32601
	rpcErrInvalidParams  = -32602
	rpcErrInternal       = -32603
)

// Server exposes CNCdeck tools and resources over JSON-RPC 2.0 MCP transports.
type Server struct {
	ctrl      *carvera.Controller
	cameraURL string
	tools     map[string]toolEntry
	toolList  []toolDefinition
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type contentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type toolCallResult struct {
	Content []contentBlock `json:"content"`
	IsError bool           `json:"isError,omitempty"`
}

// NewServer creates an MCP server backed by ctrl and an optional shop camera snapshot URL.
func NewServer(ctrl *carvera.Controller, cameraURL string) *Server {
	s := &Server{
		ctrl:      ctrl,
		cameraURL: strings.TrimSpace(cameraURL),
	}
	s.registerTools()
	return s
}

// HandleHTTP serves single JSON-RPC 2.0 MCP requests over POST /mcp.
// Notifications (requests without an id) return HTTP 202 Accepted with an empty body.
func (s *Server) HandleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRPCBodyBytes))
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, &rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: rpcErrParse, Message: "failed to read request body: " + err.Error()},
		})
		return
	}
	resp, parseFailed := s.handleRaw(r.Context(), body)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	status := http.StatusOK
	if parseFailed {
		status = http.StatusBadRequest
	}
	writeHTTPJSON(w, status, resp)
}

func writeHTTPJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ServeStdio serves newline-delimited JSON-RPC 2.0 MCP messages from r to w until EOF or ctx cancellation.
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := readLineWithLimit(br, maxRPCBodyBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			resp, _ := s.handleRaw(ctx, trimmed)
			if resp != nil {
				out, mErr := json.Marshal(resp)
				if mErr != nil {
					return mErr
				}
				out = append(out, '\n')
				if _, wErr := w.Write(out); wErr != nil {
					return wErr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// ServeHTTPProxyStdio forwards newline-delimited JSON-RPC 2.0 messages from r to
// POST <baseURL>/mcp and writes each JSON-RPC response line to w.
func ServeHTTPProxyStdio(ctx context.Context, baseURL, token string, r io.Reader, w io.Writer) error {
	endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/mcp"
	client := &http.Client{}
	br := bufio.NewReaderSize(r, 64*1024)

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := readLineWithLimit(br, maxRPCBodyBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			out, pErr := proxyOneMessage(ctx, client, endpoint, token, trimmed)
			if pErr != nil {
				return pErr
			}
			if len(out) > 0 {
				out = append(bytes.TrimSpace(out), '\n')
				if _, wErr := w.Write(out); wErr != nil {
					return wErr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

func proxyOneMessage(ctx context.Context, client *http.Client, endpoint, token string, raw []byte) ([]byte, error) {
	var peek struct {
		ID json.RawMessage `json:"id,omitempty"`
	}
	_ = json.Unmarshal(raw, &peek)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return marshalProxyError(peek.ID, rpcErrInternal, err.Error()), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(peek.ID) == 0 {
			return nil, nil
		}
		return marshalProxyError(peek.ID, rpcErrInternal, "daemon request failed: "+err.Error()), nil
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRPCBodyBytes+1))
	if err != nil {
		if len(peek.ID) == 0 {
			return nil, nil
		}
		return marshalProxyError(peek.ID, rpcErrInternal, "failed reading daemon response: "+err.Error()), nil
	}
	if len(body) > maxRPCBodyBytes {
		if len(peek.ID) == 0 {
			return nil, nil
		}
		return marshalProxyError(peek.ID, rpcErrInternal, "daemon response exceeded 16 MiB limit"), nil
	}
	if resp.StatusCode == http.StatusAccepted || len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	var compact bytes.Buffer
	if json.Compact(&compact, body) == nil && resp.StatusCode < 400 {
		return compact.Bytes(), nil
	}
	if json.Valid(body) {
		var check rpcResponse
		if json.Unmarshal(body, &check) == nil && check.JSONRPC == "2.0" {
			compact.Reset()
			_ = json.Compact(&compact, body)
			return compact.Bytes(), nil
		}
	}
	if len(peek.ID) == 0 {
		return nil, nil
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = resp.Status
	}
	return marshalProxyError(peek.ID, rpcErrInternal, fmt.Sprintf("daemon returned HTTP %d: %s", resp.StatusCode, msg)), nil
}

func marshalProxyError(id json.RawMessage, code int, message string) []byte {
	b, _ := json.Marshal(rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: message},
	})
	return b
}

func readLineWithLimit(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if len(buf)+len(chunk) > limit {
			return nil, errors.New("JSON-RPC message exceeds 16 MiB limit")
		}
		buf = append(buf, chunk...)
		if err != nil {
			return buf, err
		}
		if !isPrefix {
			return buf, nil
		}
	}
}

func (s *Server) handleRaw(ctx context.Context, raw []byte) (*rpcResponse, bool) {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: rpcErrParse, Message: "invalid JSON: " + err.Error()},
		}, true
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: rpcErrInvalidRequest, Message: "invalid JSON-RPC 2.0 request"},
		}, true
	}
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"

	switch req.Method {
	case "initialize":
		return s.handleInitialize(req), false
	case "notifications/initialized", "notifications/cancelled":
		if isNotification {
			return nil, false
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}, false
	case "ping":
		if isNotification {
			return nil, false
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}, false
	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": s.toolList},
		}, false
	case "tools/call":
		return s.handleToolsCall(ctx, req), false
	case "resources/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"resources": resourceDefinitions()},
		}, false
	case "resources/read":
		return s.handleResourcesRead(ctx, req), false
	default:
		if strings.HasPrefix(req.Method, "notifications/") && isNotification {
			return nil, false
		}
		if isNotification {
			return nil, false
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: rpcErrMethodNotFound, Message: fmt.Sprintf("unknown method %q", req.Method)},
		}, false
	}
}

func (s *Server) handleInitialize(req rpcRequest) *rpcResponse {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &params)
	}
	version := protocolVersionCurrent
	if params.ProtocolVersion == protocolVersionFallback {
		version = protocolVersionFallback
	}
	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"protocolVersion": version,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"subscribe": false, "listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "cncdeck",
				"version": "1.0.0",
			},
			"instructions": "CNCdeck MCP server for Carvera Air CNC control. All motion and actuation tools check the active autonomy policy; actions requiring human approval automatically create pending proposals.",
		},
	}
}

func (s *Server) handleToolsCall(ctx context.Context, req rpcRequest) *rpcResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: rpcErrInvalidParams, Message: "tools/call requires a valid tool name"},
		}
	}
	entry, ok := s.tools[params.Name]
	if !ok {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: rpcErrInvalidParams, Message: fmt.Sprintf("unknown tool %q", params.Name)},
		}
	}
	args := params.Arguments
	if len(bytes.TrimSpace(args)) == 0 || string(bytes.TrimSpace(args)) == "null" {
		args = json.RawMessage("{}")
	}
	meta := classifyMCPTool(params.Name, args)
	var actionID string
	deferRecord := false
	if meta.phase != "read" && s.ctrl != nil {
		// If this tool will be intercepted by the autonomy approval gate, defer
		// emitting the activity event until completion so Follow jumps once to #agent
		// instead of double-jumping (#run -> #agent).
		if meta.actionClass != "" {
			if dec, dErr := s.ctrl.EvaluateAutonomy(meta.actionClass, "mcp"); dErr == nil && (!dec.Allowed || dec.RequiresApproval) {
				deferRecord = true
			}
		}
		if !deferRecord {
			act := s.ctrl.BeginAgentAction(carvera.AgentAction{
				Tool:        params.Name,
				Summary:     meta.summary,
				Status:      "running",
				Phase:       meta.phase,
				TargetRoute: meta.targetRoute,
			})
			actionID = act.ID
		}
	}
	result := entry.handler(ctx, args)
	if s.ctrl != nil {
		status, routeOverride, errMsg, asyncRecordID := summarizeToolResultStatus(result)
		if actionID != "" {
			if asyncRecordID != "" {
				if status == "waiting_human" {
					s.ctrl.UpdateAgentActionStatus(actionID, status, routeOverride)
				}
				s.ctrl.TrackAgentActionRecord(actionID, asyncRecordID)
			} else {
				s.ctrl.FinishAgentAction(actionID, status, "", routeOverride, errMsg)
			}
		} else if deferRecord {
			route := meta.targetRoute
			if routeOverride != "" {
				route = routeOverride
			}
			phase := meta.phase
			if status == "waiting_human" {
				phase = "handoff"
			}
			s.ctrl.RecordAgentAction(carvera.AgentAction{
				Tool:        params.Name,
				Summary:     meta.summary,
				Status:      status,
				Phase:       phase,
				TargetRoute: route,
				Error:       errMsg,
			})
		}
	}
	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  result,
	}
}

// FetchCameraSnapshot retrieves a single image snapshot from the configured
// HTTP/HTTPS snapshot URL or local USB camera (avfoundation: / v4l2:).
func FetchCameraSnapshot(ctx context.Context, rawURL string) ([]byte, string, error) {
	return carvera.CaptureCameraSnapshot(ctx, rawURL)
}
