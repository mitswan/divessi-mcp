package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	idKey       = "odin_user_log_id"
	dateKey     = "odin_user_log_date"
	timeKey     = "odin_user_log_entry_time"
	depthKey    = "odin_user_log_depth_m"
	durationKey = "odin_user_log_divetime"
	siteKey     = "odin_user_log_dive_sites_id"
	noteKey     = "odin_user_log_comment"
	deletedKey  = "odin_user_log_deleted"
	resetKey    = "reset_profile_divelog_number_with_deletion"
)

type fields struct {
	Date        *string  `json:"date,omitempty" jsonschema:"Actual dive date in YYYY-MM-DD format."`
	EntryTime   *string  `json:"entry_time,omitempty" jsonschema:"Actual local entry time as HH:MM; do not guess a missing time."`
	MaxDepthM   *float64 `json:"max_depth_m,omitempty"`
	DurationMin *float64 `json:"duration_min,omitempty"`
	SiteID      *int64   `json:"site_id,omitempty" jsonschema:"Positive SSI site ID."`
	Comment     *string  `json:"comment,omitempty"`
}
type editInput struct {
	ID      int64  `json:"id"`
	Changes fields `json:"changes"`
}
type writeOutput struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}
type record map[string]json.RawMessage

type writer struct {
	client  *ssiClient
	dir     string
	account string // Synthetic fixture override; production resolves authenticated identity.
	approve func(context.Context, string) bool
	gate    sync.Mutex
}

func fieldsToRecord(f fields) (record, error) {
	r := record{}
	if f.Date != nil {
		if t, e := time.Parse("2006-01-02", *f.Date); e != nil || t.Format("2006-01-02") != *f.Date {
			return nil, errors.New("date must be a real YYYY-MM-DD date")
		}
		r[dateKey] = raw(*f.Date)
	}
	if f.EntryTime != nil {
		if t, e := time.Parse("15:04", *f.EntryTime); e != nil || t.Format("15:04") != *f.EntryTime {
			return nil, errors.New("entry_time must be a real HH:MM time")
		}
		r[timeKey] = raw(*f.EntryTime)
	}
	if f.MaxDepthM != nil {
		if *f.MaxDepthM <= 0 || *f.MaxDepthM > 1000 {
			return nil, errors.New("max_depth_m is out of range")
		}
		r[depthKey] = raw(*f.MaxDepthM)
	}
	if f.DurationMin != nil {
		if *f.DurationMin <= 0 || *f.DurationMin > 1440 {
			return nil, errors.New("duration_min is out of range")
		}
		r[durationKey] = raw(*f.DurationMin)
	}
	if f.SiteID != nil {
		if *f.SiteID <= 0 {
			return nil, errors.New("site_id must be positive")
		}
		r[siteKey] = raw(*f.SiteID)
	}
	if f.Comment != nil {
		if len(*f.Comment) > 512 {
			return nil, errors.New("comment exceeds 512 bytes")
		}
		r[noteKey] = raw(*f.Comment)
	}
	return r, nil
}

func raw(v any) json.RawMessage           { b, _ := json.Marshal(v); return b }
func jsonString(v json.RawMessage) string { var s string; _ = json.Unmarshal(v, &s); return s }
func (r record) isDeleted() bool          { b, _ := wireBool(r[deletedKey]); return b }
func same(k string, a, b json.RawMessage) bool {
	if k == timeKey {
		return clock(a) == clock(b)
	}
	if k == depthKey || k == durationKey {
		var x, y *float64
		return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && x != nil && y != nil && *x == *y
	}
	if k == dateKey || k == noteKey {
		return a != nil && b != nil && jsonString(a) == jsonString(b)
	}
	return bytes.Equal(a, b)
}
func clock(v json.RawMessage) string {
	s := jsonString(v)
	if len(s) == 8 && strings.HasSuffix(s, ":00") {
		return s[:5]
	}
	return s
}

func matches(r, fields record) bool {
	for k, v := range fields {
		if !same(k, r[k], v) {
			return false
		}
	}
	return true
}
func sameDateAndTime(a, b record) bool {
	return same(dateKey, a[dateKey], b[dateKey]) && same(timeKey, a[timeKey], b[timeKey])
}

func (c *ssiClient) records(ctx context.Context, token string) (map[int64]record, error) {
	var result struct {
		Details []record `json:"logbook_details"`
	}
	if err := c.request(ctx, "get_divelog", url.Values{"token": {token}, "lang": {"eng"}}, &result); err != nil {
		return nil, err
	}
	if result.Details == nil {
		return nil, errors.New("SSI did not return an authoritative logbook array")
	}
	rows := map[int64]record{}
	for _, r := range result.Details {
		var id int64
		_, valid := wireBool(r[deletedKey])
		if json.Unmarshal(r[idKey], &id) != nil || id <= 0 || rows[id] != nil || !valid {
			return nil, errors.New("SSI returned an ambiguous dive record")
		}
		rows[id] = r
	}
	return rows, nil
}

func (m *writer) identity(ctx context.Context, token string) (string, error) {
	if m.account != "" {
		return m.account, nil
	}
	var p struct {
		MID    json.RawMessage `json:"mid"`
		UserID json.RawMessage `json:"user_id"`
	}
	if err := m.client.request(ctx, "get_user_data", url.Values{"token": {token}, "lang": {"eng"}}, &p); err != nil {
		return "", err
	}
	for _, field := range []json.RawMessage{p.MID, p.UserID} {
		var n json.Number
		if json.Unmarshal(field, &n) == nil {
			if id, err := n.Int64(); err == nil && id > 0 {
				return fmt.Sprintf("SSI account %d", id), nil
			}
		}
	}
	return "", errors.New("cannot verify the authenticated SSI account identity for a write")
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (m *writer) run(ctx context.Context, op string, id int64, in fields) (writeOutput, error) {
	var out writeOutput
	if m.dir == "" || m.approve == nil {
		return out, errors.New("writes disabled: configure a private local write journal")
	}
	if !m.gate.TryLock() {
		return out, errors.New("another SSI write is in progress")
	}
	defer m.gate.Unlock()
	if !filepath.IsAbs(m.dir) {
		return out, errors.New("write journal directory must be absolute and private")
	}
	if info, e := os.Lstat(m.dir); e != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return out, errors.New("write journal directory must already exist with mode 0700")
	}
	pending := filepath.Join(m.dir, "pending")
	if _, e := os.Lstat(pending); !os.IsNotExist(e) {
		return out, errors.New("writes frozen: a pending or inaccessible journal must be reviewed locally")
	}
	changes, err := fieldsToRecord(in)
	if err != nil {
		return out, err
	}
	switch op {
	case "create":
		if in.Date == nil || in.EntryTime == nil || in.MaxDepthM == nil || in.DurationMin == nil {
			return out, errors.New("create requires the real date, entry time, maximum depth and duration")
		}
	case "edit":
		if id <= 0 || len(changes) == 0 {
			return out, errors.New("edit requires a positive SSI server ID and at least one change")
		}
	case "remove":
		if id <= 0 {
			return out, errors.New("remove requires a positive SSI server ID")
		}
	default:
		return out, errors.New("unsupported mutation")
	}
	token, err := m.client.session(ctx)
	if err != nil {
		return out, err
	}
	account, err := m.identity(ctx, token)
	if err != nil {
		return out, err
	}
	before, err := m.client.records(ctx, token)
	if err != nil {
		return out, err
	}
	current := before[id]
	payload := record{}
	if op == "create" {
		for _, r := range before {
			if !r.isDeleted() && sameDateAndTime(r, changes) {
				return out, errors.New("an active dive already has that date and entry time; review for duplicates")
			}
		}
		payload[idKey] = raw(nil)
	} else {
		if current == nil || current.isDeleted() {
			return out, errors.New("no active SSI dive found for that server ID")
		}
		if jsonString(current[dateKey]) == "" || clock(current[timeKey]) == "" {
			return out, errors.New("target is missing its date or time; write cannot be safely qualified")
		}
		for k, v := range current {
			payload[k] = v
		}
		for _, k := range []string{"internalPk", "needsUpload", "localSiteId", "localBuddyIds", resetKey} {
			delete(payload, k)
		}
		if op == "edit" && matches(current, changes) {
			return out, errors.New("requested edits already match the saved dive")
		}
	}
	for k, v := range changes {
		payload[k] = v
	}
	if op == "remove" {
		payload[deletedKey] = raw(true)
		payload[resetKey] = raw(false)
	}
	previous, _ := json.Marshal(current)
	body, err := json.Marshal(payload)
	if err != nil {
		return out, errors.New("could not encode SSI write")
	}
	preview := record{}
	for _, k := range []string{idKey, dateKey, timeKey, depthKey, durationKey, siteKey, noteKey, deletedKey, resetKey} {
		if v := payload[k]; len(v) > 0 {
			preview[k] = v
		}
	}
	data, _ := json.MarshalIndent(preview, "", "  ")
	if len(data) > 2048 {
		return out, errors.New("write preview exceeds local review limit")
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("divessi-write-v1\x00%q\x00%q\x00%d\x00%s", account, op, id, body)))
	summary := fmt.Sprintf("Account: %s\nOperation: %s\nTarget SSI server ID: %d (zero = new record)\nRequested saved values:\n%s\n\nType allow_once to authorize this exact write.", account, op, id, data)
	deadline, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	approved := false
	if op == "create" {
		if found, ok := consumeOperatorApproval(m.dir, summary); found {
			if !ok {
				return out, errors.New("the local one-shot approval is expired or does not match this account and dive")
			}
			approved = true
		}
	}
	if (!approved && !m.approve(deadline, summary)) || deadline.Err() != nil {
		return out, errors.New("write was not approved in the local confirmation dialog")
	}
	f, err := os.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return out, errors.New("cannot claim write journal; no write sent")
	}
	_, werr := fmt.Fprintf(f, "operation=%s target=%d digest=%x\n", op, id, sum)
	syncErr := f.Sync()
	closeErr := f.Close()
	dirErr := syncDir(m.dir)
	if errors.Join(werr, syncErr, closeErr, dirErr) != nil {
		return out, errors.New("write journal could not be committed; no write sent")
	}
	clear := func() error {
		if e := os.Remove(pending); e != nil {
			return e
		}
		return syncDir(m.dir)
	}
	failBeforeSend := func() (writeOutput, error) {
		if clear() != nil {
			return out, errors.New("preflight did not pass and journal could not be cleared; no write sent")
		}
		return out, errors.New("preflight changed or expired; no write sent")
	}
	verifiedAccount, err := m.identity(deadline, token)
	if err != nil || verifiedAccount != account {
		return failBeforeSend()
	}
	fresh, err := m.client.records(deadline, token)
	if err != nil {
		return failBeforeSend()
	}
	if op == "create" {
		for _, r := range fresh {
			if !r.isDeleted() && sameDateAndTime(r, changes) {
				return failBeforeSend()
			}
		}
	} else {
		now, _ := json.Marshal(fresh[id])
		if !bytes.Equal(now, previous) {
			return failBeforeSend()
		}
	}
	if deadline.Err() != nil {
		return failBeforeSend()
	}
	uncertain := func() (writeOutput, error) {
		return out, errors.New("SSI write outcome unverified; local journal frozen, do not retry before reconciling the logbook")
	}
	var receipt struct {
		ID int64 `json:"odin_user_log_id"`
	}
	if err = m.client.exchange(deadline, http.MethodPost, "save_divelog", url.Values{"token": {token}, "lang": {"eng"}}, url.Values{"json_data": {string(body)}}, &receipt); err != nil {
		return uncertain()
	}
	verifiedAccount, verifyErr := m.identity(deadline, token)
	if verifyErr != nil || verifiedAccount != account {
		return uncertain()
	}
	after, err := m.client.records(deadline, token)
	if err != nil {
		return uncertain()
	}
	switch op {
	case "create":
		var candidates []int64
		for uid, r := range after {
			if fresh[uid] == nil && !r.isDeleted() && matches(r, changes) {
				candidates = append(candidates, uid)
			}
		}
		if len(candidates) != 1 || (receipt.ID != 0 && receipt.ID != candidates[0]) {
			return uncertain()
		}
		id = candidates[0]
	case "edit":
		if after[id] == nil || after[id].isDeleted() || !matches(after[id], changes) {
			return uncertain()
		}
	case "remove":
		if after[id] == nil || !after[id].isDeleted() {
			return uncertain()
		}
	}
	if clear() != nil {
		return out, errors.New("SSI change was read back, but the journal could not be cleared; review before further writes")
	}
	return writeOutput{ID: id, Status: "verified"}, nil
}

// An operator may preapprove one exact create from the private local host.
// There is no MCP argument or API for issuing this permit. Edit/remove still
// require the desktop confirmation, and the durable pending journal applies.
type operatorPermit struct {
	Action        string    `json:"action"`
	PreviewSHA256 string    `json:"preview_sha256"`
	ExpiresAt     time.Time `json:"expires_at"`
}

func consumeOperatorApproval(dir, preview string) (found, approved bool) {
	p := filepath.Join(dir, "approve-once.json")
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return false, false
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 1024 {
		return true, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return true, false
	}
	var permit operatorPermit
	now := time.Now()
	sum := sha256.Sum256([]byte(preview))
	if json.Unmarshal(b, &permit) != nil || permit.Action != "allow_once" || permit.PreviewSHA256 != fmt.Sprintf("%x", sum) || !now.Before(permit.ExpiresAt) || permit.ExpiresAt.Sub(now) > 5*time.Minute {
		return true, false
	}
	if os.Remove(p) != nil || syncDir(dir) != nil {
		return true, false
	}
	return true, true
}

func localApproval(ctx context.Context, preview string) bool {
	cmd := exec.CommandContext(ctx, "/usr/bin/zenity", "--entry", "--title=DiveSSI: approve one write", "--text="+html.EscapeString(preview))
	output, err := cmd.Output()
	return err == nil && strings.TrimSuffix(string(output), "\n") == "allow_once"
}

func addWriteTools(server *mcp.Server, client *ssiClient) {
	m := &writer{client: client, dir: os.Getenv("DIVESSI_WRITE_DIR"), approve: localApproval}
	annotations := func(destructive bool) *mcp.ToolAnnotations {
		return &mcp.ToolAnnotations{DestructiveHint: boolPtr(destructive), OpenWorldHint: boolPtr(true)}
	}
	mcp.AddTool(server, &mcp.Tool{Name: "create_dive", Description: "Create one real SSI dive. Requires local desktop confirmation and exact read-back.", Annotations: annotations(false)}, func(ctx context.Context, _ *mcp.CallToolRequest, in fields) (*mcp.CallToolResult, writeOutput, error) {
		o, e := m.run(ctx, "create", 0, in)
		return nil, o, e
	})
	mcp.AddTool(server, &mcp.Tool{Name: "edit_dive", Description: "Edit specified fields of a saved dive by SSI server ID. Preserves unrelated fields. Requires local desktop confirmation and exact read-back.", Annotations: annotations(true)}, func(ctx context.Context, _ *mcp.CallToolRequest, in editInput) (*mcp.CallToolResult, writeOutput, error) {
		o, e := m.run(ctx, "edit", in.ID, in.Changes)
		return nil, o, e
	})
	mcp.AddTool(server, &mcp.Tool{Name: "remove_dive", Description: "Soft-delete one saved dive by SSI server ID. Requires local desktop confirmation and read-back of its deletion flag.", Annotations: annotations(true)}, func(ctx context.Context, _ *mcp.CallToolRequest, in detailInput) (*mcp.CallToolResult, writeOutput, error) {
		o, e := m.run(ctx, "remove", in.ID, fields{})
		return nil, o, e
	})
}
