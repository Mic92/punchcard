package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// setupAPITest returns a test app, its router, and a valid API token for user 1.
func setupAPITest(t *testing.T) (*App, http.Handler, string) {
	t.Helper()

	app := setupTestApp(t)

	token, err := app.createAPIToken(t.Context(), 1, "test", time.Time{})
	if err != nil {
		t.Fatalf("failed to create API token: %v", err)
	}

	router, err := newRouter(app)
	if err != nil {
		t.Fatalf("failed to create router: %v", err)
	}

	return app, router, token
}

// apiRequest performs an authenticated API request and decodes the JSON response.
func apiRequest(t *testing.T, router http.Handler, token, method, path, body string) (int, map[string]any) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)

	var decoded map[string]any

	if recorder.Body.Len() > 0 {
		err := json.Unmarshal(recorder.Body.Bytes(), &decoded)
		if err != nil {
			t.Fatalf("response is not valid JSON: %v\n%s", err, recorder.Body.String())
		}
	}

	return recorder.Code, decoded
}

// expectStatus fails the test when the HTTP status does not match.
func expectStatus(t *testing.T, label string, got, want int, response map[string]any) {
	t.Helper()

	if got != want {
		t.Fatalf("%s status = %d, want %d: %v", label, got, want, response)
	}
}

func TestAPIRequiresToken(t *testing.T) {
	t.Parallel()

	_, router, _ := setupAPITest(t)

	status, response := apiRequest(t, router, "", http.MethodGet, "/api/v1/status", "")
	expectStatus(t, "no token", status, http.StatusUnauthorized, response)

	if response["error"] == "" {
		t.Error("expected an error message in the response")
	}

	status, response = apiRequest(t, router, "pc_wrong", http.MethodGet, "/api/v1/status", "")
	expectStatus(t, "bad token", status, http.StatusUnauthorized, response)
}

func TestAPIStartTimer(t *testing.T) {
	t.Parallel()

	_, router, token := setupAPITest(t)

	status, response := apiRequest(t, router, token, http.MethodPost,
		"/api/v1/timers/start", `{"description": "write report"}`)
	expectStatus(t, "start", status, http.StatusCreated, response)

	started, isMap := response["started"].(map[string]any)
	if !isMap || started["description"] != "write report" || started["is_running"] != true {
		t.Fatalf("unexpected started entry: %v", response)
	}

	status, response = apiRequest(t, router, token, http.MethodGet, "/api/v1/status", "")
	expectStatus(t, "status", status, http.StatusOK, response)

	if response["running"] != true {
		t.Fatalf("expected running status, got %v", response)
	}

	// Starting a second timer stops the first one.
	status, response = apiRequest(t, router, token, http.MethodPost,
		"/api/v1/timers/start", `{"description": "second task"}`)
	expectStatus(t, "second start", status, http.StatusCreated, response)

	stopped, isSlice := response["stopped"].([]any)
	if !isSlice || len(stopped) != 1 {
		t.Fatalf("expected one stopped entry, got %v", response["stopped"])
	}
}

func TestAPIStopTimer(t *testing.T) {
	t.Parallel()

	_, router, token := setupAPITest(t)

	status, response := apiRequest(t, router, token, http.MethodPost,
		"/api/v1/timers/start", `{"description": "task"}`)
	expectStatus(t, "start", status, http.StatusCreated, response)

	status, response = apiRequest(t, router, token, http.MethodPost, "/api/v1/timers/stop", "")
	expectStatus(t, "stop", status, http.StatusOK, response)

	stopped, isSlice := response["stopped"].([]any)
	if !isSlice || len(stopped) != 1 {
		t.Fatalf("expected one stopped entry, got %v", response["stopped"])
	}

	status, response = apiRequest(t, router, token, http.MethodGet, "/api/v1/status", "")
	expectStatus(t, "status", status, http.StatusOK, response)

	if response["running"] != false || response["today_entries"] != float64(1) {
		t.Fatalf("unexpected status after stop: %v", response)
	}
}

func TestAPIStartTimerRequiresDescription(t *testing.T) {
	t.Parallel()

	_, router, token := setupAPITest(t)

	status, response := apiRequest(t, router, token, http.MethodPost, "/api/v1/timers/start", `{}`)
	expectStatus(t, "start without description", status, http.StatusBadRequest, response)
}

func TestAPIEntries(t *testing.T) {
	t.Parallel()

	app, router, token := setupAPITest(t)

	start, _ := time.Parse(timestampLayout, testMondayNine)
	insertTestEntry(t, app.store, "billable work", testMonday, start, start.Add(2*time.Hour), false, true)

	status, response := apiRequest(t, router, token, http.MethodGet,
		"/api/v1/entries?from="+testMonday+"&to="+testMonday, "")
	expectStatus(t, "entries", status, http.StatusOK, response)

	entries, isSlice := response["entries"].([]any)
	if !isSlice || len(entries) != 1 {
		t.Fatalf("expected one entry, got %v", response["entries"])
	}

	entry, isMap := entries[0].(map[string]any)
	if !isMap || entry["description"] != "billable work" || entry["duration_seconds"] != float64(7200) {
		t.Fatalf("unexpected entry: %v", entries[0])
	}
}

func TestAPIUpdateEntry(t *testing.T) {
	t.Parallel()

	app, router, token := setupAPITest(t)

	start, _ := time.Parse(timestampLayout, testMondayNine)
	insertTestEntry(t, app.store, "draft", testMonday, start, start.Add(time.Hour), false, true)

	status, response := apiRequest(t, router, token, http.MethodPatch, "/api/v1/entries/1",
		`{"description": "final report", "duration": "2:30", "billable": false}`)
	expectStatus(t, "update", status, http.StatusOK, response)

	updated, isMap := response["updated"].(map[string]any)
	if !isMap || updated["description"] != "final report" ||
		updated["duration_seconds"] != float64(9000) || updated["billable"] != false {
		t.Fatalf("unexpected updated entry: %v", response)
	}

	status, response = apiRequest(t, router, token, http.MethodPatch, "/api/v1/entries/1", `{}`)
	expectStatus(t, "empty update", status, http.StatusBadRequest, response)

	status, response = apiRequest(t, router, token, http.MethodPatch, "/api/v1/entries/999",
		`{"billable": true}`)
	expectStatus(t, "missing entry", status, http.StatusNotFound, response)
}

func TestAPIDeleteEntry(t *testing.T) {
	t.Parallel()

	app, router, token := setupAPITest(t)

	start, _ := time.Parse(timestampLayout, testMondayNine)
	insertTestEntry(t, app.store, "obsolete", testMonday, start, start.Add(time.Hour), false, true)

	status, response := apiRequest(t, router, token, http.MethodDelete, "/api/v1/entries/1", "")
	expectStatus(t, "delete", status, http.StatusOK, response)

	deleted, isMap := response["deleted"].(map[string]any)
	if !isMap || deleted["description"] != "obsolete" {
		t.Fatalf("unexpected delete receipt: %v", response)
	}

	status, response = apiRequest(t, router, token, http.MethodDelete, "/api/v1/entries/1", "")
	expectStatus(t, "delete again", status, http.StatusNotFound, response)
}

func TestAPIExport(t *testing.T) {
	t.Parallel()

	app, router, token := setupAPITest(t)

	start, _ := time.Parse(timestampLayout, testMondayNine)
	insertTestEntry(t, app.store, "billable work", testMonday, start, start.Add(2*time.Hour), false, true)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/export?month=2026-03", nil)
	req.Header.Set("Authorization", "Bearer "+token)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("export status = %d, want 200", recorder.Code)
	}

	var kimaiEntries []KimaiTimeEntry

	err := json.Unmarshal(recorder.Body.Bytes(), &kimaiEntries)
	if err != nil {
		t.Fatalf("export is not valid Kimai JSON: %v", err)
	}

	if len(kimaiEntries) != 1 || kimaiEntries[0].Description != "billable work" {
		t.Fatalf("unexpected export: %+v", kimaiEntries)
	}
}
