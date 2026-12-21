package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOperatorPreapprovalIsExactAndSingleUse(t *testing.T) {
	dir := t.TempDir()
	preview := "approved fixture preview"
	sum := sha256.Sum256([]byte(preview))
	permit := operatorPermit{Action: "allow_once", PreviewSHA256: fmt.Sprintf("%x", sum), ExpiresAt: time.Now().Add(time.Minute)}
	encoded, _ := json.Marshal(permit)
	if err := os.WriteFile(filepath.Join(dir, "approve-once.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if found, approved := consumeOperatorApproval(dir, "different preview"); !found || approved {
		t.Fatalf("wrong payload: %v %v", found, approved)
	}
	if found, approved := consumeOperatorApproval(dir, preview); !found || !approved {
		t.Fatalf("exact payload: %v %v", found, approved)
	}
	if found, approved := consumeOperatorApproval(dir, preview); found || approved {
		t.Fatalf("replayed approval: %v %v", found, approved)
	}
}

func TestWriteIdentityAcceptsNumericStrings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("what") != "get_user_data" {
			t.Error("not a profile request")
		}
		w.Write([]byte(`{"mid":"42","user_id":"fixture-alias"}`))
	}))
	defer srv.Close()
	m := &writer{client: &ssiClient{base: srv.URL + "/app", http: srv.Client()}}
	got, err := m.identity(context.Background(), "fixture-token")
	if err != nil || got != "SSI account 42" {
		t.Fatalf("identity: %q %v", got, err)
	}
}

func TestWriteCycleVerifiesExactRecords(t *testing.T) {
	rows := map[int64]map[string]any{}
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("what") {
		case "get_divelog":
			out := []map[string]any{}
			for _, row := range rows {
				out = append(out, row)
			}
			json.NewEncoder(w).Encode(map[string]any{"logbook_details": out})
		case "save_divelog":
			posts++
			if r.Method != "POST" || r.URL.Query().Get("token") != "fixture-token" || r.URL.Query().Has("json_data") {
				t.Error("invalid save request")
			}
			r.ParseForm()
			var row map[string]any
			if err := json.Unmarshal([]byte(r.PostForm.Get("json_data")), &row); err != nil {
				t.Error(err)
			}
			id, _ := row["odin_user_log_id"].(float64)
			if id == 0 {
				id = 42
				row["odin_user_log_id"] = id
				row["fixture_unknown"] = "preserved"
			} else if row["fixture_unknown"] != "preserved" {
				t.Error("unknown field lost")
			}
			if reset, exists := row["reset_profile_divelog_number_with_deletion"]; exists && reset != false {
				t.Error("profile reset was requested")
			}
			rows[int64(id)] = row
			json.NewEncoder(w).Encode(map[string]any{"result": "fixture", "odin_user_log_id": id})
		default:
			t.Error("unexpected action")
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	approvals := 0
	m := &writer{client: &ssiClient{base: srv.URL + "/app", http: srv.Client(), token: "fixture-token"}, dir: dir, approve: func(_ context.Context, p string) bool { approvals++; return strings.Contains(p, "fixture-account") }}
	m.account = "fixture-account"
	depth, duration := 12.5, 30.
	date, clock := "2026-01-02", "09:05"
	created, err := m.run(context.Background(), "create", 0, fields{Date: &date, EntryTime: &clock, MaxDepthM: &depth, DurationMin: &duration})
	if err != nil || created.ID != 42 || created.Status != "verified" {
		t.Fatalf("create: %+v %v", created, err)
	}
	note := "fixture note"
	updated, err := m.run(context.Background(), "edit", 42, fields{Comment: &note})
	if err != nil || updated.ID != 42 {
		t.Fatalf("edit: %+v %v", updated, err)
	}
	removed, err := m.run(context.Background(), "remove", 42, fields{})
	if err != nil || removed.ID != 42 || posts != 3 || approvals != 3 {
		t.Fatalf("remove: %+v %v, posts=%d approvals=%d", removed, err, posts, approvals)
	}
}

func TestUnverifiedSaveFreezesWritesAcrossInstances(t *testing.T) {
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts++
			w.Write([]byte(`{"success":true}`))
			return
		}
		w.Write([]byte(`{"logbook_details":[]}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	makeWriter := func(accept bool) *writer {
		return &writer{client: &ssiClient{base: srv.URL + "/app", http: srv.Client(), token: "fixture-token"}, dir: dir, account: "fixture-account", approve: func(context.Context, string) bool { return accept }}
	}
	depth, duration := 8., 15.
	date, clock := "2026-01-02", "09:00"
	input := fields{Date: &date, EntryTime: &clock, MaxDepthM: &depth, DurationMin: &duration}
	if _, err := makeWriter(false).run(context.Background(), "create", 0, input); err == nil || posts != 0 {
		t.Fatalf("decline: %v, posts=%d", err, posts)
	}
	if _, err := makeWriter(true).run(context.Background(), "create", 0, input); err == nil || posts != 1 {
		t.Fatalf("expected uncertainty: %v, posts=%d", err, posts)
	}
	if _, err := os.Stat(filepath.Join(dir, "pending")); err != nil {
		t.Fatal(err)
	}
	if _, err := makeWriter(true).run(context.Background(), "create", 0, input); err == nil || posts != 1 {
		t.Fatalf("uncertain save was retried: %v, posts=%d", err, posts)
	}
}
