package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// requestTimeout bounds every API call so scripts never hang.
const requestTimeout = 30 * time.Second

// errAPI is wrapped around error messages returned by the server.
var errAPI = errors.New("server error")

// client talks to the punchcard JSON API.
type client struct {
	config  cliConfig
	jsonOut bool
	http    http.Client
}

// newClient creates an API client for the given configuration.
func newClient(config cliConfig, jsonOut bool) *client {
	//nolint:exhaustruct // http.Client defaults are fine.
	return &client{config: config, jsonOut: jsonOut, http: http.Client{Timeout: requestTimeout}}
}

// request performs an authenticated API call and returns the response body.
func (c *client) request(method, path, body string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	// The user of the CLI chooses the server URL and entry IDs, so the gosec
	// SSRF finding does not apply here.
	url := c.config.URL + "/api/v1" + path

	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body)) //nolint:gosec // G704
	if err != nil {
		return nil, fmt.Errorf("failed to build request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.config.Token)

	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req) //nolint:gosec // G704: see above.
	if err != nil {
		return nil, fmt.Errorf("request to %s failed: %w", c.config.URL, err)
	}
	defer resp.Body.Close() //nolint:errcheck // Nothing useful to do with a close error here.

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode >= http.StatusBadRequest {
		return nil, fmt.Errorf("%w (HTTP %d): %s", errAPI, resp.StatusCode, apiErrorMessage(responseBody))
	}

	return responseBody, nil
}

// apiErrorMessage extracts the "error" field from an API error response,
// falling back to the raw body.
func apiErrorMessage(body []byte) string {
	var payload struct {
		Error string `json:"error"`
	}

	err := json.Unmarshal(body, &payload)
	if err == nil && payload.Error != "" {
		return payload.Error
	}

	return string(body)
}

// call performs a request and decodes the JSON response into result. When the
// client is in JSON mode, the raw response is written to stdout instead.
func (c *client) call(stdout io.Writer, method, path, body string, result any) error {
	responseBody, err := c.request(method, path, body)
	if err != nil {
		return err
	}

	if c.jsonOut {
		_, err = stdout.Write(responseBody)
		if err != nil {
			return fmt.Errorf("failed to write output: %w", err)
		}

		return nil
	}

	err = json.Unmarshal(responseBody, result)
	if err != nil {
		return fmt.Errorf("failed to decode server response: %w", err)
	}

	return nil
}

// entry mirrors the API's time entry representation.
type entry struct {
	ID              int    `json:"id"`
	Description     string `json:"description"`
	Date            string `json:"date"`
	StartTime       string `json:"start_time"`
	EndTime         string `json:"end_time"`
	IsRunning       bool   `json:"is_running"`
	Billable        bool   `json:"billable"`
	DurationSeconds int    `json:"duration_seconds"`
	Duration        string `json:"duration"`
}

// statusResponse mirrors GET /api/v1/status.
type statusResponse struct {
	Running      bool    `json:"running"`
	RunningEntry *entry  `json:"running_entry"`
	Date         string  `json:"date"`
	TodayEntries int     `json:"today_entries"`
	TodayHours   float64 `json:"today_hours"`
}

// startResponse mirrors POST /api/v1/timers/start.
type startResponse struct {
	Started entry   `json:"started"`
	Stopped []entry `json:"stopped"`
}

// stopResponse mirrors POST /api/v1/timers/stop.
type stopResponse struct {
	Stopped []entry `json:"stopped"`
}

// updateResponse mirrors PATCH /api/v1/entries/{id}.
type updateResponse struct {
	Updated entry `json:"updated"`
}

// deleteResponse mirrors DELETE /api/v1/entries/{id}.
type deleteResponse struct {
	Deleted entry `json:"deleted"`
}

// entriesResponse mirrors GET /api/v1/entries.
type entriesResponse struct {
	From    string  `json:"from"`
	To      string  `json:"to"`
	Entries []entry `json:"entries"`
}

// ping checks that the server is reachable and the API key works.
func (c *client) ping() error {
	_, err := c.request(http.MethodGet, "/status", "")

	return err
}
