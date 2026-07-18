package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gorilla/mux"
	_ "github.com/mattn/go-sqlite3"
)

const (
	testMonday      = "2026-03-02"
	testMondayNine  = "2026-03-02T09:00:00"
	timestampLayout = "2006-01-02T15:04:05"
)

// setupTestApp creates an App with an in-memory SQLite database for testing.
func setupTestApp(t *testing.T) *App {
	t.Helper()

	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}

	err = applySchema(t.Context(), database, sqliteSchema)
	if err != nil {
		t.Fatalf("failed to create tables: %v", err)
	}

	store := newSQLiteStore(database)

	userID, err := store.CreateUser(t.Context(), User{
		ID:          0,
		OIDCSubject: "test-sub",
		Email:       "test@example.com",
		Name:        "Test User",
		CreatedAt:   time.Now(),
		LastLoginAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("failed to insert test user: %v", err)
	}

	if userID != 1 {
		t.Fatalf("expected test user ID 1, got %d", userID)
	}

	return &App{
		store:     store,
		templates: nil,
		auth:      nil,
		config: Config{
			Port:        "",
			DatabaseURL: "",
			OIDC: OIDCConfig{
				IssuerURL:    "",
				ClientID:     "",
				ClientSecret: "",
				RedirectURL:  "",
			},
			Snowflakes: false,
			DevUser:    "",
		},
	}
}

// insertTestEntry inserts a time entry for the test user through the store.
func insertTestEntry(t *testing.T, store Store, desc string, date string,
	startTime, endTime time.Time, isRunning, billable bool,
) {
	t.Helper()

	entryDate, err := time.Parse("2006-01-02", date)
	if err != nil {
		t.Fatalf("invalid test date %q: %v", date, err)
	}

	entryID, err := store.CreateEntry(t.Context(), 1, desc, entryDate, startTime)
	if err != nil {
		t.Fatalf("failed to insert test entry: %v", err)
	}

	err = store.UpdateEntry(t.Context(), TimeEntry{
		ID:          entryID,
		Description: desc,
		Date:        entryDate,
		StartTime:   startTime,
		EndTime:     endTime,
		IsRunning:   isRunning,
		Billable:    billable,
	})
	if err != nil {
		t.Fatalf("failed to update test entry: %v", err)
	}
}

// expectString fails the test when got != want.
func expectString(t *testing.T, label, got, want string) {
	t.Helper()

	if got != want {
		t.Errorf("%s = %s, want %s", label, got, want)
	}
}

func TestCombineDateTimeRange(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		date      time.Time
		start     time.Time
		end       time.Time
		wantBegin string
		wantEnd   string
	}{
		{
			name:      "same day, times on correct date",
			date:      time.Date(2026, 3, 2, 0, 0, 0, 0, time.Local),
			start:     time.Date(2026, 3, 2, 9, 0, 0, 0, time.Local),
			end:       time.Date(2026, 3, 2, 11, 30, 0, 0, time.Local),
			wantBegin: testMondayNine,
			wantEnd:   "2026-03-02T11:30:00",
		},
		{
			name:      "times on wrong date (edited on different day)",
			date:      time.Date(2026, 3, 2, 0, 0, 0, 0, time.Local),
			start:     time.Date(2026, 3, 6, 14, 0, 0, 0, time.Local),
			end:       time.Date(2026, 3, 6, 15, 30, 0, 0, time.Local),
			wantBegin: "2026-03-02T14:00:00",
			wantEnd:   "2026-03-02T15:30:00",
		},
		{
			name:      "midnight crossing - end on next day",
			date:      time.Date(2026, 3, 10, 0, 0, 0, 0, time.Local),
			start:     time.Date(2026, 3, 10, 23, 30, 0, 0, time.Local),
			end:       time.Date(2026, 3, 11, 0, 30, 0, 0, time.Local),
			wantBegin: "2026-03-10T23:30:00",
			wantEnd:   "2026-03-11T00:30:00",
		},
		{
			name:      "short entry",
			date:      time.Date(2026, 6, 1, 0, 0, 0, 0, time.Local),
			start:     time.Date(2026, 6, 1, 12, 0, 0, 0, time.Local),
			end:       time.Date(2026, 6, 1, 12, 5, 0, 0, time.Local),
			wantBegin: "2026-06-01T12:00:00",
			wantEnd:   "2026-06-01T12:05:00",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			begin, end := combineDateTimeRange(testCase.date, testCase.start, testCase.end)

			expectString(t, "begin", begin.Format(timestampLayout), testCase.wantBegin)
			expectString(t, "end", end.Format(timestampLayout), testCase.wantEnd)
		})
	}
}

func TestExportDateMatchesEntryDate(t *testing.T) {
	t.Parallel()

	app := setupTestApp(t)

	// Simulate the core bug scenario:
	// Entry is for Monday 2026-03-02, but StartTime/EndTime were set on Friday 2026-03-06
	// (as happens when editing an entry's duration on a different day)
	fridayStart := time.Date(2026, 3, 6, 14, 0, 0, 0, time.Local)
	fridayEnd := time.Date(2026, 3, 6, 15, 30, 0, 0, time.Local)

	insertTestEntry(t, app.store, "Task on Monday", testMonday, fridayStart, fridayEnd, false, true)

	// Fetch entries via getEntriesForDate (the same path the export uses)
	entryDate := time.Date(2026, 3, 2, 0, 0, 0, 0, time.Local)

	entries := app.getEntriesForDate(t.Context(), 1, entryDate)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}

	entry := entries[0]

	// Simulate the export conversion (same logic as handleMonthExport/handleDateExport)
	beginTime, endTime := combineDateTimeRange(entry.Date, entry.StartTime, entry.EndTime)

	// The exported Begin/End must be on Monday, NOT Friday
	expectString(t, "exported Begin date", beginTime.Format(dateFormat), testMonday)

	// The time-of-day should be preserved from the StartTime
	expectString(t, "exported Begin time", beginTime.Format("15:04:05"), "14:00:00")

	wantDuration := 1*time.Hour + 30*time.Minute
	if gotDuration := endTime.Sub(beginTime); gotDuration != wantDuration {
		t.Errorf("exported duration = %v, want %v", gotDuration, wantDuration)
	}
}

func TestExportMidnightCrossingEntry(t *testing.T) {
	t.Parallel()

	app := setupTestApp(t)

	// Entry starts at 23:30 and ends at 00:30 the next day
	start := time.Date(2026, 3, 10, 23, 30, 0, 0, time.Local)
	end := time.Date(2026, 3, 11, 0, 30, 0, 0, time.Local)

	insertTestEntry(t, app.store, "Late night work", "2026-03-10", start, end, false, true)

	entryDate := time.Date(2026, 3, 10, 0, 0, 0, 0, time.Local)

	entries := app.getEntriesForDate(t.Context(), 1, entryDate)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}

	entry := entries[0]
	beginTime, endTime := combineDateTimeRange(entry.Date, entry.StartTime, entry.EndTime)

	expectString(t, "Begin", beginTime.Format(timestampLayout), "2026-03-10T23:30:00")
	// End should be on the next day, preserving the 1h duration
	expectString(t, "End", endTime.Format(timestampLayout), "2026-03-11T00:30:00")

	if gotDuration := endTime.Sub(beginTime); gotDuration != 1*time.Hour {
		t.Errorf("duration = %v, want 1h0m0s", gotDuration)
	}
}

func TestExportEditedEntryPreservesDate(t *testing.T) {
	t.Parallel()

	app := setupTestApp(t)
	ctx := t.Context()

	// Create an entry for Wednesday via createEntry
	wednesday := time.Date(2026, 3, 4, 0, 0, 0, 0, time.Local)

	entry, err := app.createEntry(ctx, 1, "Wednesday work", wednesday)
	if err != nil {
		t.Fatalf("failed to create entry: %v", err)
	}

	// Stop the entry
	entry.IsRunning = false

	entry.EndTime = time.Now()

	err = app.store.UpdateEntry(ctx, entry)
	if err != nil {
		t.Fatalf("failed to stop entry: %v", err)
	}

	// Simulate editing the duration to 2 hours (same logic as handleEditTime)
	duration := 2 * time.Hour
	entryDate := entry.Date
	editEndTime := time.Date(entryDate.Year(), entryDate.Month(), entryDate.Day(), 17, 0, 0, 0, time.Local)
	entry.StartTime = editEndTime.Add(-duration)
	entry.EndTime = editEndTime

	err = app.store.UpdateEntry(ctx, entry)
	if err != nil {
		t.Fatalf("failed to update entry: %v", err)
	}

	// Re-fetch and export
	updated, err := app.store.GetEntry(ctx, 1, entry.ID)
	if err != nil {
		t.Fatalf("failed to get entry: %v", err)
	}

	beginTime, endTime := combineDateTimeRange(updated.Date, updated.StartTime, updated.EndTime)

	expectString(t, "Begin date after edit", beginTime.Format(dateFormat), "2026-03-04")

	if gotDuration := endTime.Sub(beginTime); gotDuration != 2*time.Hour {
		t.Errorf("exported duration = %v, want 2h0m0s", gotDuration)
	}
}

func TestExportKimaiJSONStructure(t *testing.T) {
	t.Parallel()

	app := setupTestApp(t)

	// Insert entries across multiple days
	monStart := time.Date(2026, 3, 2, 9, 0, 0, 0, time.Local)
	monEnd := time.Date(2026, 3, 2, 10, 30, 0, 0, time.Local)
	insertTestEntry(t, app.store, "Monday task", testMonday, monStart, monEnd, false, true)

	tueStart := time.Date(2026, 3, 3, 14, 0, 0, 0, time.Local)
	tueEnd := time.Date(2026, 3, 3, 16, 15, 0, 0, time.Local)
	insertTestEntry(t, app.store, "Tuesday task", "2026-03-03", tueStart, tueEnd, false, false)

	// Fetch month entries the same way export does
	entries := app.getMonthEntries(t.Context(), 1, 2026, time.March)
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}

	kimaiEntries := make([]KimaiTimeEntry, 0, len(entries))
	for _, entry := range entries {
		kimaiEntries = append(kimaiEntries, toKimaiEntry(entry))
	}

	jsonData, err := json.Marshal(kimaiEntries)
	if err != nil {
		t.Fatalf("failed to marshal JSON: %v", err)
	}

	var parsed []KimaiTimeEntry

	err = json.Unmarshal(jsonData, &parsed)
	if err != nil {
		t.Fatalf("failed to unmarshal JSON: %v", err)
	}

	if len(parsed) != 2 {
		t.Fatalf("expected 2 entries in JSON, got %d", len(parsed))
	}

	// Entry 1: Monday, billable
	expectString(t, "entry 0 Begin", parsed[0].Begin, testMondayNine)
	expectString(t, "entry 0 End", parsed[0].End, "2026-03-02T10:30:00")
	expectString(t, "entry 0 Description", parsed[0].Description, "Monday task")

	if !parsed[0].Billable {
		t.Error("entry 0 should be billable")
	}

	// Entry 2: Tuesday, not billable
	expectString(t, "entry 1 Begin", parsed[1].Begin, "2026-03-03T14:00:00")
	expectString(t, "entry 1 End", parsed[1].End, "2026-03-03T16:15:00")

	if parsed[1].Billable {
		t.Error("entry 1 should not be billable")
	}
}

func TestExportRunningEntryHasNoEnd(t *testing.T) {
	t.Parallel()

	app := setupTestApp(t)

	start := time.Date(2026, 3, 5, 10, 0, 0, 0, time.Local)
	insertTestEntry(t, app.store, "Running task", "2026-03-05", start, time.Time{}, true, true)

	entries := app.getMonthEntries(t.Context(), 1, 2026, time.March)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}

	// Running entry: only anchor begin to entry date, no end
	kimaiEntry := toKimaiEntry(entries[0])

	expectString(t, "running entry End", kimaiEntry.End, "")
	expectString(t, "Begin", kimaiEntry.Begin, "2026-03-05T10:00:00")
}

// kimaiGetEntry represents the full response from Kimai's GET /api/timesheets.
type kimaiGetEntry struct {
	ID           int             `json:"id"`
	Activity     int             `json:"activity"`
	Project      int             `json:"project"`
	User         int             `json:"user"`
	Tags         json.RawMessage `json:"tags"`
	Begin        string          `json:"begin"`
	End          string          `json:"end"`
	Duration     int             `json:"duration"`
	Break        int             `json:"break"`
	Description  *string         `json:"description"`
	Rate         float64         `json:"rate"`
	InternalRate float64         `json:"internalRate"`
	Exported     bool            `json:"exported"`
	Billable     bool            `json:"billable"`
	MetaFields   json.RawMessage `json:"metaFields"`
}

// loadKimaiFixture parses the reference Kimai export from testdata and checks
// its begin/end timestamp format (which includes a timezone offset).
func loadKimaiFixture(t *testing.T) []kimaiGetEntry {
	t.Helper()

	kimaiData, err := os.ReadFile("testdata/kimai-export.json")
	if err != nil {
		t.Fatalf("failed to read kimai fixture: %v", err)
	}

	var kimaiEntries []kimaiGetEntry

	err = json.Unmarshal(kimaiData, &kimaiEntries)
	if err != nil {
		t.Fatalf("failed to parse kimai fixture: %v", err)
	}

	if len(kimaiEntries) == 0 {
		t.Fatal("kimai fixture has no entries")
	}

	for entryIdx, fixtureEntry := range kimaiEntries {
		// Kimai GET format: 2026-03-10T10:00:00+0100
		_, err := time.Parse("2006-01-02T15:04:05-0700", fixtureEntry.Begin)
		if err != nil {
			t.Errorf("kimai entry %d: unexpected begin format %q: %v", entryIdx, fixtureEntry.Begin, err)
		}

		if fixtureEntry.End == "" {
			continue
		}

		_, err = time.Parse("2006-01-02T15:04:05-0700", fixtureEntry.End)
		if err != nil {
			t.Errorf("kimai entry %d: unexpected end format %q: %v", entryIdx, fixtureEntry.End, err)
		}
	}

	return kimaiEntries
}

// TestExportCompatibleWithKimaiSchema validates that our export JSON can be parsed
// alongside real Kimai API responses, and that the fields Kimai requires for import are present.
// The fixture testdata/kimai-export.json contains synthetic data matching the Kimai GET /api/timesheets schema.
func TestExportCompatibleWithKimaiSchema(t *testing.T) {
	t.Parallel()

	kimaiEntries := loadKimaiFixture(t)

	// Now build our export and verify it's valid for Kimai POST
	// (Kimai POST accepts timestamps without timezone — confirmed via live API test)
	app := setupTestApp(t)

	start := time.Date(2026, 3, 10, 10, 0, 0, 0, time.Local)
	end := time.Date(2026, 3, 10, 12, 30, 0, 0, time.Local)
	insertTestEntry(t, app.store, "Test entry", "2026-03-10", start, end, false, true)

	entries := app.getMonthEntries(t.Context(), 1, 2026, time.March)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}

	kimaiPost := toKimaiEntry(entries[0])

	postJSON, err := json.Marshal(kimaiPost)
	if err != nil {
		t.Fatalf("failed to marshal our export: %v", err)
	}

	// Verify required fields for POST /api/timesheets are present
	var postMap map[string]any

	err = json.Unmarshal(postJSON, &postMap)
	if err != nil {
		t.Fatalf("failed to unmarshal our export: %v", err)
	}

	for _, field := range []string{"project", "activity", "begin"} {
		if _, ok := postMap[field]; !ok {
			t.Errorf("missing required Kimai field: %s", field)
		}
	}

	// Verify our begin/end format is parseable (no timezone = Kimai assumes server local)
	_, err = time.Parse(timestampLayout, kimaiPost.Begin)
	if err != nil {
		t.Errorf("our Begin format invalid: %v", err)
	}

	_, err = time.Parse(timestampLayout, kimaiPost.End)
	if err != nil {
		t.Errorf("our End format invalid: %v", err)
	}

	// Verify our exported times match the Kimai reference entry (stripping the timezone suffix)
	expectString(t, "Begin", kimaiPost.Begin, kimaiEntries[0].Begin[:len(timestampLayout)])
	expectString(t, "End", kimaiPost.End, kimaiEntries[0].End[:len(timestampLayout)])
	expectString(t, "Description", kimaiPost.Description, *kimaiEntries[0].Description)
}

func TestDateExportHTTPHandler(t *testing.T) {
	t.Parallel()

	app := setupTestApp(t)

	start := time.Date(2026, 3, 2, 9, 0, 0, 0, time.Local)
	end := time.Date(2026, 3, 2, 11, 0, 0, 0, time.Local)
	insertTestEntry(t, app.store, "Handler test", testMonday, start, end, false, true)

	// Build a request with the user injected into the context, as AuthMiddleware does
	user := &User{
		ID:          1,
		OIDCSubject: "test-sub",
		Email:       "test@example.com",
		Name:        "Test User",
		CreatedAt:   time.Time{},
		LastLoginAt: time.Time{},
	}
	ctx := context.WithValue(t.Context(), userContextKey, user)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/2026-03-02.json", nil)
	req = mux.SetURLVars(req, map[string]string{"date": testMonday})

	recorder := httptest.NewRecorder()
	app.handleDateExport(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("handler returned status %d: %s", recorder.Code, recorder.Body.String())
	}

	expectString(t, "Content-Type", recorder.Header().Get("Content-Type"), "application/json")

	if recorder.Header().Get("Content-Disposition") == "" {
		t.Error("missing Content-Disposition header")
	}

	var entries []KimaiTimeEntry

	err := json.Unmarshal(recorder.Body.Bytes(), &entries)
	if err != nil {
		t.Fatalf("failed to parse response JSON: %v", err)
	}

	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}

	expectString(t, "Begin", entries[0].Begin, testMondayNine)
	expectString(t, "End", entries[0].End, "2026-03-02T11:00:00")
}
