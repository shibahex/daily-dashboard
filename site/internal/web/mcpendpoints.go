package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"dashboard/internal/assistant"
	"dashboard/internal/auth"
	"dashboard/internal/dashmcp"
	"dashboard/internal/httpx"
	"dashboard/internal/problem"
	"dashboard/internal/taskmcp"
	"dashboard/internal/workspace"
)

// The MCP endpoints: /mcp/{mcp} serves one of the MCPs tab's MCPs to an AI outside the dashboard
// (a local model in LM Studio or Open WebUI, Claude Desktop…), with the user's MCP token. It's
// MCP's Streamable HTTP transport, each message answered with JSON and no event stream (a GET
// gets 405). The tools are the chat's, on the same user's data and allowed by the same policy:
// the dashboard's and Taskwarrior's gateways run here, MyFitnessPal's and Anki's MCPs in the
// user's sandbox, in a session of their own.

// endpointMCPs are the MCPs at /mcp/{id}, in the order the Account page lists them.
var endpointMCPs = []struct{ ID, Label string }{
	{"dashboard", "Dashboard"}, {"myfitnesspal", "MyFitnessPal"}, {"anki", "Anki"}, {"taskwarrior", "Taskwarrior"},
}

// notReady says what an MCP that isn't ready (mcpReady) needs.
var notReady = map[string]string{
	"myfitnesspal": "MyFitnessPal isn't connected: connect it on the dashboard's Account page",
	"anki":         "Anki isn't connected: set it up on the dashboard's Account page",
	"taskwarrior":  "Taskwarrior isn't installed on the dashboard's server",
}

const maxMCPMessage = 1 << 20

func (ui *UI) mcpEndpoint(w http.ResponseWriter, r *http.Request) {
	user, ws := ui.user(r), ui.ws(r)
	name := r.PathValue("mcp")
	if !slices.Contains(assistant.KnownMCPs, name) || !user.Policy.AllowsMCP(name) {
		httpx.WriteError(w, http.StatusNotFound, "no such MCP, or your admin hasn't allowed it for you")
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxMCPMessage+1))
	if err != nil || len(data) > maxMCPMessage {
		httpx.WriteError(w, http.StatusRequestEntityTooLarge, "too large")
		return
	}
	server, call := ui.endpointServer(r.Context(), user, ws, name)
	reply := server.Handle(bytes.TrimSpace(data), call)
	if reply == nil { // a notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(reply)
}

// endpointServer is the MCP server at /mcp/{name}, and how it runs a tool.
func (ui *UI) endpointServer(ctx context.Context, user auth.User, ws *workspace.Workspace, name string) (taskmcp.Server, taskmcp.CallFunc) {
	server := taskmcp.Server{Name: name, Instructions: assistant.MCPInstructions(name)}
	if !mcpReady(ws, name) {
		server.List = func() ([]taskmcp.Tool, error) { return nil, problem.Unavailablef(notReady[name]) }
		return server, nil
	}
	switch name {
	case "dashboard":
		server.Tools = dashmcp.Tools
		return server, func(tool string, arguments json.RawMessage) (taskmcp.Result, error) {
			return dashmcp.NewGateway(ws).Call(tool, arguments), nil
		}
	case "taskwarrior":
		server.Tools = taskmcp.Tools
		return server, func(tool string, arguments json.RawMessage) (taskmcp.Result, error) {
			return taskmcp.NewGateway(ws.Tasks).Call(tool, arguments), nil
		}
	}
	open := func() (*toolSession, error) {
		session, err := ui.tools().openFor(ui, user.ID, name, ws, []string{name})
		if err != nil {
			return nil, fmt.Errorf("%w: %v", problem.Unavailablef("Couldn't start the tools"), err)
		}
		return session, nil
	}
	server.List = func() ([]taskmcp.Tool, error) {
		session, err := open()
		if err != nil {
			return nil, err
		}
		tools := []taskmcp.Tool{}
		for _, t := range session.lists[name] {
			tool := taskmcp.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}
			if assistant.ReadOnlyTool(t.Name, t.Annotations.ReadOnlyHint) {
				tool.Annotations = taskmcp.ReadOnly
			}
			tools = append(tools, tool)
		}
		return tools, nil
	}
	return server, func(tool string, arguments json.RawMessage) (taskmcp.Result, error) {
		session, err := open()
		if err != nil {
			return taskmcp.Result{Text: problem.Public(err), IsError: true}, nil
		}
		ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		result, err := session.clients[name].Call(ctx, tool, arguments)
		if err != nil {
			ui.tools().close(user.ID, name) // a server that failed is started again next time
			return taskmcp.Result{Text: problem.Public(err), IsError: true}, nil
		}
		if assistant.ChangesDiary(name + toolSep + tool) {
			go ws.MyFitnessPal.SyncAfterOutsideChange() // so the Today tab shows the change
		}
		return taskmcp.Result{Text: result.Text, IsError: result.IsError}, nil
	}
}

// ---------- the Account page's card ----------

// mcpEndpointsView is the AI tab's card about the MCP endpoints.
type mcpEndpointsView struct {
	Endpoints []mcpEndpointView // the ones the user's admin allows
	HasToken  bool
	NewToken  string // shown once, right after it's made
	Example   string // an mcp.json with every endpoint
}

type mcpEndpointView struct {
	ID, Label, URL string
	Ready          bool
}

func (ui *UI) mcpEndpointsView(r *http.Request, token string) mcpEndpointsView {
	user, ws := ui.user(r), ui.ws(r)
	view := mcpEndpointsView{HasToken: ui.Auth.HasToken(auth.ByMCPToken, user.ID), NewToken: token}
	type server struct {
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	}
	servers := map[string]server{}
	if token == "" {
		token = "YOUR_MCP_TOKEN"
	}
	for _, m := range endpointMCPs {
		if !user.Policy.AllowsMCP(m.ID) {
			continue
		}
		endpoint := mcpEndpointView{ID: m.ID, Label: m.Label, URL: ui.siteURL(r) + "/mcp/" + m.ID, Ready: mcpReady(ws, m.ID)}
		view.Endpoints = append(view.Endpoints, endpoint)
		servers[m.ID] = server{URL: endpoint.URL, Headers: map[string]string{"Authorization": "Bearer " + token}}
	}
	example, _ := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	view.Example = string(example)
	return view
}

func (ui *UI) makeMCPToken(w http.ResponseWriter, r *http.Request) {
	user := ui.user(r)
	token, err := ui.Auth.NewToken(auth.ByMCPToken, user.ID)
	if err == nil {
		err = ui.Workspaces.SetToken(user, auth.ByMCPToken, token)
	}
	if err != nil {
		fail(w, err)
		return
	}
	ui.render(w, "mcp-endpoints", ui.mcpEndpointsView(r, token))
}

func (ui *UI) removeMCPToken(w http.ResponseWriter, r *http.Request) {
	user := ui.user(r)
	if err := ui.Auth.RemoveToken(auth.ByMCPToken, user.ID); err != nil {
		fail(w, err)
		return
	}
	ui.Workspaces.Prune(user.ID)
	announce(w, say("MCP token removed: apps using it can't reach your tools until they have a new one"))
	ui.render(w, "mcp-endpoints", ui.mcpEndpointsView(r, ""))
}
