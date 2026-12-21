package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLoginAndLogbookThroughMCP(t *testing.T) {
	var logins, reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/app/a21.php" || q.Get("brand") != "SSI" {
			t.Errorf("unexpected wire contract: %s %s", r.Method, r.URL.Path)
		}
		switch q.Get("what") {
		case "authenticate":
			logins.Add(1)
			if q.Get("l") != "fixture@example.invalid" || q.Get("p") != "fixture-password" || q.Has("token") || q.Has("lang") {
				t.Error("wrong login parameters")
			}
			w.Write([]byte(`{"authenticated":"1","token":"fixture-token"}`))
		case "get_divelog":
			reads.Add(1)
			if q.Get("token") != "fixture-token" || q.Get("lang") != "eng" || q.Has("p") {
				t.Error("wrong logbook parameters")
			}
			w.Write([]byte(`{"logbook_details":[{"odin_user_log_id":2,"odin_user_log_date":"2025-04-03","odin_user_log_depth_m":9.1,"odin_user_log_divetime":53,"odin_user_log_comment":"private fixture comment"},{"odin_user_log_id":9,"odin_user_log_deleted":"1"},{"odin_user_log_id":3,"odin_user_log_date":"2025-04-04"}]}`))
		default:
			t.Error("unexpected operation")
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	toClient, toServer := mcp.NewInMemoryTransports()
	backend := &ssiClient{base: srv.URL + "/app", http: srv.Client(), login: "fixture@example.invalid", password: "fixture-password"}
	ss, err := newServer(backend).Connect(ctx, toServer, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "test"}, nil).Connect(ctx, toClient, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 2 || logins.Load() != 0 || reads.Load() != 0 {
		t.Fatalf("discovery was not lazy: %v", err)
	}
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || r.IsError {
			t.Fatalf("%s: %v %v", name, err, r)
		}
		return r
	}
	r := call("list_dives", map[string]any{"limit": 1})
	raw, _ := json.Marshal(r.StructuredContent)
	var list listOutput
	if err := json.Unmarshal(raw, &list); err != nil || list.Total != 2 || len(list.Dives) != 1 || list.Dives[0].ID != 3 {
		t.Fatalf("unexpected list: %s (%v)", raw, err)
	}
	r = call("get_dive", map[string]any{"id": 2})
	raw, _ = json.Marshal(r.StructuredContent)
	if !strings.Contains(string(raw), `"max_depth_m":9.1`) || strings.Contains(string(raw), "private fixture comment") || logins.Load() != 1 || reads.Load() != 2 {
		t.Fatalf("unexpected detail or session reuse: %s", raw)
	}
}

func TestLogbookRejectsUnprovenEmptyResponse(t *testing.T) {
	for _, body := range []string{`{"message":"upstream business error"}`, `{"logbook_details":null}`, `{"logbook_details":[{}]}`, `{"logbook_details":[]}{}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
		c := &ssiClient{base: srv.URL + "/app", http: srv.Client(), token: "fixture-token"}
		_, err := c.dives(context.Background())
		srv.Close()
		if err == nil {
			t.Fatalf("accepted invalid or ambiguous logbook: %s", body)
		}
	}
}

func TestClientDoesNotFollowCredentialBearingRedirect(t *testing.T) {
	var forwarded atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Add(1) }))
	defer sink.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL+"/?token=fixture-token", 302)
	}))
	defer srv.Close()
	c := &ssiClient{base: srv.URL + "/app", http: directHTTP(), token: "fixture-token"}
	_, err := c.dives(context.Background())
	if err == nil || forwarded.Load() != 0 || strings.Contains(err.Error(), "fixture-token") {
		t.Fatalf("redirect followed or token leaked: %v", err)
	}
}
