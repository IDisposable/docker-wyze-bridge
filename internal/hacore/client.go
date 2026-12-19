// Package hacore talks to Home Assistant Core through the Supervisor
// proxy, with the add-on's SUPERVISOR_TOKEN. The add-on needs
// homeassistant_api.
package hacore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// Client is an HA Core API client. BaseURL is HA's root, for example
// http://supervisor/core.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// Session is one authenticated websocket connection. It is not safe
// for concurrent use.
type Session struct {
	conn *websocket.Conn
	next int
}

// Open dials HA's websocket API and authenticates.
func (c *Client) Open(ctx context.Context) (*Session, error) {
	wsURL := "ws" + strings.TrimPrefix(c.BaseURL, "http") + "/websocket"
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, _, err := websocket.DefaultDialer.DialContext(dctx, wsURL, nil)
	if err != nil {
		return nil, err
	}
	s := &Session{conn: conn}
	if err := s.auth(dctx, c.Token); err != nil {
		conn.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) auth(ctx context.Context, token string) error {
	s.deadline(ctx)
	var msg struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if err := s.conn.ReadJSON(&msg); err != nil {
		return err
	}
	if msg.Type != "auth_required" {
		return fmt.Errorf("hacore: got %q, want auth_required", msg.Type)
	}
	if err := s.conn.WriteJSON(map[string]string{"type": "auth", "access_token": token}); err != nil {
		return err
	}
	if err := s.conn.ReadJSON(&msg); err != nil {
		return err
	}
	if msg.Type != "auth_ok" {
		return fmt.Errorf("hacore: auth: %s %s", msg.Type, msg.Message)
	}
	return nil
}

func (s *Session) deadline(ctx context.Context) {
	dl, ok := ctx.Deadline()
	if !ok {
		dl = time.Now().Add(30 * time.Second)
	}
	_ = s.conn.NetConn().SetDeadline(dl)
}

// Close closes the connection.
func (s *Session) Close() { _ = s.conn.Close() }

// Call sends one command and decodes its result into out (out may be nil).
func (s *Session) Call(ctx context.Context, cmd map[string]any, out any) error {
	s.next++
	id := s.next
	cmd["id"] = id
	s.deadline(ctx)
	if err := s.conn.WriteJSON(cmd); err != nil {
		return err
	}
	for {
		var msg struct {
			ID      int             `json:"id"`
			Type    string          `json:"type"`
			Success bool            `json:"success"`
			Result  json.RawMessage `json:"result"`
			Error   struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := s.conn.ReadJSON(&msg); err != nil {
			return err
		}
		if msg.ID != id || msg.Type != "result" {
			continue
		}
		if !msg.Success {
			return fmt.Errorf("hacore: %v: %s %s", cmd["type"], msg.Error.Code, msg.Error.Message)
		}
		if out == nil || len(msg.Result) == 0 {
			return nil
		}
		return json.Unmarshal(msg.Result, out)
	}
}

// RegistryEntry is one row of HA's entity registry.
type RegistryEntry struct {
	EntityID      string `json:"entity_id"`
	Platform      string `json:"platform"`
	UniqueID      string `json:"unique_id"`
	ConfigEntryID string `json:"config_entry_id"`
	DeviceID      string `json:"device_id"`
	AreaID        string `json:"area_id"`
}

// Device is one row of HA's device registry.
type Device struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	NameByUser string `json:"name_by_user"`
	AreaID     string `json:"area_id"`
}

// DeviceRegistry lists HA's device registry.
func (s *Session) DeviceRegistry(ctx context.Context) ([]Device, error) {
	var out []Device
	err := s.Call(ctx, map[string]any{"type": "config/device_registry/list"}, &out)
	return out, err
}

// UpdateDevice sets a device's user name and area. Empty values are
// left out.
func (s *Session) UpdateDevice(ctx context.Context, deviceID, nameByUser, areaID string) error {
	cmd := map[string]any{"type": "config/device_registry/update", "device_id": deviceID}
	if nameByUser != "" {
		cmd["name_by_user"] = nameByUser
	}
	if areaID != "" {
		cmd["area_id"] = areaID
	}
	return s.Call(ctx, cmd, nil)
}

// EntityRegistry lists HA's entity registry.
func (s *Session) EntityRegistry(ctx context.Context) ([]RegistryEntry, error) {
	var out []RegistryEntry
	err := s.Call(ctx, map[string]any{"type": "config/entity_registry/list"}, &out)
	return out, err
}

// ConfigEntryIDs returns the IDs of the config entries of one domain.
func (s *Session) ConfigEntryIDs(ctx context.Context, domain string) (map[string]bool, error) {
	var out []struct {
		EntryID string `json:"entry_id"`
	}
	if err := s.Call(ctx, map[string]any{"type": "config_entries/get", "domain": domain}, &out); err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(out))
	for _, e := range out {
		ids[e.EntryID] = true
	}
	return ids, nil
}

// SetEntryTitle renames a config entry.
func (s *Session) SetEntryTitle(ctx context.Context, entryID, title string) error {
	return s.Call(ctx, map[string]any{"type": "config_entries/update", "entry_id": entryID, "title": title}, nil)
}

// UpdateEntity changes an entity's ID and name. Empty values are left out.
func (s *Session) UpdateEntity(ctx context.Context, entityID, newEntityID, name string) error {
	cmd := map[string]any{"type": "config/entity_registry/update", "entity_id": entityID}
	if newEntityID != "" && newEntityID != entityID {
		cmd["new_entity_id"] = newEntityID
	}
	if name != "" {
		cmd["name"] = name
	}
	return s.Call(ctx, cmd, nil)
}

// FlowResult is a config flow step answer.
type FlowResult struct {
	Type   string            `json:"type"`
	FlowID string            `json:"flow_id"`
	StepID string            `json:"step_id"`
	Errors map[string]string `json:"errors"`
	Reason string            `json:"reason"`
	Result json.RawMessage   `json:"result"`
}

// EntryID is the config entry a create_entry result made. HA gives the
// entry as an object; an ID string is also accepted.
func (r FlowResult) EntryID() string {
	var obj struct {
		EntryID string `json:"entry_id"`
	}
	if json.Unmarshal(r.Result, &obj) == nil && obj.EntryID != "" {
		return obj.EntryID
	}
	var id string
	if json.Unmarshal(r.Result, &id) == nil {
		return id
	}
	return ""
}

const flowPath = "/api/config/config_entries/flow"

// StartFlow starts a config flow for handler.
func (c *Client) StartFlow(ctx context.Context, handler string) (FlowResult, error) {
	var r FlowResult
	err := c.rest(ctx, http.MethodPost, flowPath, map[string]any{"handler": handler, "show_advanced_options": false}, &r)
	return r, err
}

// FlowStep submits user input to a flow step.
func (c *Client) FlowStep(ctx context.Context, flowID string, input map[string]any) (FlowResult, error) {
	var r FlowResult
	err := c.rest(ctx, http.MethodPost, flowPath+"/"+flowID, input, &r)
	return r, err
}

// AbortFlow ends a flow that did not finish.
func (c *Client) AbortFlow(ctx context.Context, flowID string) error {
	return c.rest(ctx, http.MethodDelete, flowPath+"/"+flowID, nil, nil)
}

func (c *Client) rest(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("hacore: %s %s: %s %s", method, path, resp.Status, strings.TrimSpace(string(data)))
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

// ErrFlow is returned when a config flow ends without an entry.
var ErrFlow = errors.New("hacore: config flow did not create an entry")
