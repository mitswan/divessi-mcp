package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxResponse = 32 << 20

type ssiClient struct {
	base            string
	http            *http.Client
	login, password string
	mu              sync.Mutex
	token           string
}

// SSI puts secrets in query strings. Do not follow redirects, use environment
// proxies, or return raw transport errors/response bodies to callers.
func directHTTP() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (c *ssiClient) request(ctx context.Context, action string, params url.Values, out any) error {
	return c.exchange(ctx, http.MethodGet, action, params, nil, out)
}

func (c *ssiClient) exchange(ctx context.Context, method, action string, params, form url.Values, out any) error {
	for k, v := range map[string]string{"what": action, "ssiapp": "0815_IOS", "version": "IOS_5.0.43", "appVersion": "5.0.43", "platform": "IOS", "context": "s", "brand": "SSI"} {
		params.Set(k, v)
	}
	var bodyReader io.Reader
	if form != nil {
		bodyReader = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/a21.php?"+params.Encode(), bodyReader)
	if err != nil {
		return errors.New("could not construct SSI request")
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("User-Agent", "Dart/3.12 (dart:io)")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("SSI request failed or timed out")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("SSI %s returned HTTP %d", action, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return errors.New("could not read SSI response")
	}
	if len(body) > maxResponse {
		return errors.New("SSI response exceeds the size limit")
	}
	if err = json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("SSI %s returned an invalid JSON response", action)
	}
	return nil
}

func (c *ssiClient) session(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		return c.token, nil
	}
	if c.login == "" || c.password == "" {
		return "", errors.New("configure DIVESSI_TOKEN or both DIVESSI_LOGIN and DIVESSI_PASSWORD in the server environment")
	}
	var result struct {
		Authenticated json.RawMessage
		Token         string
	}
	if err := c.request(ctx, "authenticate", url.Values{"l": {c.login}, "p": {c.password}}, &result); err != nil {
		return "", err
	}
	ok, valid := wireBool(result.Authenticated)
	if !valid || !ok || strings.TrimSpace(result.Token) == "" {
		return "", errors.New("SSI did not accept authentication")
	}
	c.token = result.Token
	return c.token, nil
}

func wireBool(raw json.RawMessage) (value, valid bool) {
	switch string(raw) {
	case `true`, `1`, `"1"`, `"true"`:
		return true, true
	case `false`, `0`, `"0"`, `"false"`, `null`, ``:
		return false, true
	default:
		return false, false
	}
}

type wireDive struct {
	ID          int64           `json:"odin_user_log_id"`
	Date        string          `json:"odin_user_log_date"`
	EntryTime   string          `json:"odin_user_log_entry_time"`
	MaxDepthM   *float64        `json:"odin_user_log_depth_m"`
	DurationMin *float64        `json:"odin_user_log_divetime"`
	SiteID      *int64          `json:"odin_user_log_dive_sites_id"`
	Deleted     json.RawMessage `json:"odin_user_log_deleted"`
}

type dive struct {
	ID          int64    `json:"id"`
	Date        string   `json:"date,omitempty"`
	EntryTime   string   `json:"entry_time,omitempty"`
	MaxDepthM   *float64 `json:"max_depth_m,omitempty"`
	DurationMin *float64 `json:"duration_min,omitempty"`
	SiteID      *int64   `json:"site_id,omitempty"`
}

func (c *ssiClient) dives(ctx context.Context) ([]dive, error) {
	token, err := c.session(ctx)
	if err != nil {
		return nil, err
	}
	var result struct {
		Details []wireDive `json:"logbook_details"`
	}
	if err = c.request(ctx, "get_divelog", url.Values{"token": {token}, "lang": {"eng"}}, &result); err != nil {
		return nil, err
	}
	if result.Details == nil {
		return nil, errors.New("SSI response did not contain a logbook array; cannot confirm it is empty")
	}
	rows := make([]dive, 0, len(result.Details))
	seen := make(map[int64]struct{}, len(result.Details))
	for _, r := range result.Details {
		deleted, valid := wireBool(r.Deleted)
		if !valid {
			return nil, errors.New("SSI response contained an invalid deletion flag")
		}
		if deleted {
			continue
		}
		if _, exists := seen[r.ID]; exists || r.ID <= 0 {
			return nil, errors.New("SSI response contained a missing or duplicate active dive ID")
		}
		seen[r.ID] = struct{}{}
		rows = append(rows, dive{ID: r.ID, Date: r.Date, EntryTime: r.EntryTime, MaxDepthM: r.MaxDepthM, DurationMin: r.DurationMin, SiteID: r.SiteID})
	}
	return rows, nil
}

type listInput struct {
	Limit  int `json:"limit,omitempty" jsonschema:"Maximum dives to return, 1–100; default 25."`
	Offset int `json:"offset,omitempty" jsonschema:"Number of active dives to skip; default zero."`
}
type listOutput struct {
	Total   int    `json:"total"`
	Offset  int    `json:"offset"`
	HasMore bool   `json:"has_more"`
	Dives   []dive `json:"dives"`
}
type detailInput struct {
	ID int64 `json:"id" jsonschema:"The positive SSI server ID from list_dives, not a logbook dive number."`
}

func newServer(client *ssiClient) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "divessi-mcp", Version: "0.2.0"}, nil)
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(true)}
	mcp.AddTool(server, &mcp.Tool{Name: "list_dives", Description: "Read active dives from your SSI logbook, newest date/time first. Returns a page and the total active count.", Annotations: readOnly}, func(ctx context.Context, _ *mcp.CallToolRequest, in listInput) (*mcp.CallToolResult, listOutput, error) {
		if in.Limit == 0 {
			in.Limit = 25
		}
		if in.Limit < 1 || in.Limit > 100 || in.Offset < 0 {
			return nil, listOutput{}, errors.New("limit must be between 1 and 100 and offset must be nonnegative")
		}
		rows, err := client.dives(ctx)
		if err != nil {
			return nil, listOutput{}, err
		}
		slices.SortFunc(rows, func(a, b dive) int {
			if n := strings.Compare(b.Date, a.Date); n != 0 {
				return n
			}
			if n := strings.Compare(b.EntryTime, a.EntryTime); n != 0 {
				return n
			}
			if a.ID > b.ID {
				return -1
			}
			if a.ID < b.ID {
				return 1
			}
			return 0
		})
		start := min(in.Offset, len(rows))
		end := min(start+in.Limit, len(rows))
		return nil, listOutput{Total: len(rows), Offset: in.Offset, HasMore: end < len(rows), Dives: rows[start:end]}, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "get_dive", Description: "Read one active SSI dive by its server ID. Returns summary fields only, not free-text notes or personal profile data.", Annotations: readOnly}, func(ctx context.Context, _ *mcp.CallToolRequest, in detailInput) (*mcp.CallToolResult, dive, error) {
		if in.ID <= 0 {
			return nil, dive{}, errors.New("id must be a positive SSI server ID")
		}
		rows, err := client.dives(ctx)
		if err != nil {
			return nil, dive{}, err
		}
		for _, d := range rows {
			if d.ID == in.ID {
				return nil, d, nil
			}
		}
		return nil, dive{}, errors.New("no active SSI dive found for that server ID")
	})
	addWriteTools(server, client)
	return server
}

func boolPtr(b bool) *bool { return &b }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c := &ssiClient{base: "https://api.divessi.com/app", http: directHTTP(), login: os.Getenv("DIVESSI_LOGIN"), password: os.Getenv("DIVESSI_PASSWORD"), token: os.Getenv("DIVESSI_TOKEN")}
	if err := newServer(c).Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "divessi-mcp: stdio session ended with an error")
		os.Exit(1)
	}
}
