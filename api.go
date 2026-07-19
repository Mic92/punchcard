package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
)

// maxAPIBodySize limits JSON request bodies to protect against abuse.
const maxAPIBodySize = 64 * 1024

// Static errors for API request validation failures.
var (
	errDescriptionRequired = errors.New("description is required")
	errInvalidJSONBody     = errors.New("request body is not valid JSON")
	errEditRunningEntry    = errors.New("cannot set a duration on a running entry; stop it first")
	errNoFieldsToUpdate    = errors.New("no fields to update; provide description, duration, billable, or date")
)

// apiEntry is the JSON representation of a time entry returned by the API.
type apiEntry struct {
	ID              int    `json:"id"`
	Description     string `json:"description"`
	Date            string `json:"date"`
	StartTime       string `json:"start_time,omitempty"`
	EndTime         string `json:"end_time,omitempty"`
	IsRunning       bool   `json:"is_running"`
	Billable        bool   `json:"billable"`
	DurationSeconds int    `json:"duration_seconds"`
	Duration        string `json:"duration"`
}

// toAPIEntry converts a time entry into its API representation.
func toAPIEntry(entry TimeEntry) apiEntry {
	result := apiEntry{
		ID:              entry.ID,
		Description:     entry.Description,
		Date:            entry.Date.Format(dateFormat),
		StartTime:       "",
		EndTime:         "",
		IsRunning:       entry.IsRunning,
		Billable:        entry.Billable,
		DurationSeconds: int(entry.Duration().Seconds()),
		Duration:        entry.DurationString(),
	}

	if !entry.StartTime.IsZero() {
		result.StartTime = entry.StartTime.Format(time.RFC3339)
	}

	if !entry.EndTime.IsZero() {
		result.EndTime = entry.EndTime.Format(time.RFC3339)
	}

	return result
}

func toAPIEntries(entries []TimeEntry) []apiEntry {
	result := make([]apiEntry, 0, len(entries))
	for _, entry := range entries {
		result = append(result, toAPIEntry(entry))
	}

	return result
}

// writeAPIJSON writes a JSON response with the given status code.
func writeAPIJSON(writer http.ResponseWriter, status int, payload any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)

	err := json.NewEncoder(writer).Encode(payload)
	if err != nil {
		log.Printf("Error encoding API response: %v", err)
	}
}

// writeAPIError writes a JSON error response.
func writeAPIError(writer http.ResponseWriter, status int, message string) {
	writeAPIJSON(writer, status, map[string]string{"error": message})
}

// apiAuthMiddleware authenticates API requests via "Authorization: Bearer <token>".
func (a *App) apiAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		token, found := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		if !found || !strings.HasPrefix(token, tokenPrefix) {
			writeAPIError(writer, http.StatusUnauthorized,
				"missing or malformed Authorization header; expected 'Authorization: Bearer pc_...' "+
					"(create an API key on the profile page)")

			return
		}

		user, err := a.authenticateAPIToken(req.Context(), token)
		if errors.Is(err, errTokenNotFound) || errors.Is(err, errTokenExpired) {
			writeAPIError(writer, http.StatusUnauthorized,
				"API key is unknown, revoked, or expired; create a new one on the profile page")

			return
		}

		if err != nil {
			log.Printf("Error authenticating API token: %v", err)
			writeAPIError(writer, http.StatusInternalServerError, "internal server error")

			return
		}

		ctx := context.WithValue(req.Context(), userContextKey, user)
		next.ServeHTTP(writer, req.WithContext(ctx))
	})
}

// parseAPIEntryID parses the {id} route variable, writing a JSON error on failure.
func parseAPIEntryID(writer http.ResponseWriter, req *http.Request) (int, bool) {
	entryID, err := strconv.Atoi(mux.Vars(req)["id"])
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid entry id in URL; expected /api/v1/entries/{id}")

		return 0, false
	}

	return entryID, true
}

// requireAPIUser returns the authenticated user or writes a JSON 401 response.
func requireAPIUser(writer http.ResponseWriter, req *http.Request) *User {
	user := GetUserFromContext(req)
	if user == nil {
		writeAPIError(writer, http.StatusUnauthorized, "not authenticated")
	}

	return user
}

// handleAPIStatus reports the currently running timer and today's totals.
func (a *App) handleAPIStatus(writer http.ResponseWriter, req *http.Request) {
	user := requireAPIUser(writer, req)
	if user == nil {
		return
	}

	ctx := req.Context()

	runningEntries, err := a.store.ListRunningEntries(ctx, user.ID)
	if err != nil {
		log.Printf("Error listing running entries: %v", err)
		writeAPIError(writer, http.StatusInternalServerError, "internal server error")

		return
	}

	todayEntries := a.getEntriesForDate(ctx, user.ID, todayStart())

	response := struct {
		Running      bool      `json:"running"`
		RunningEntry *apiEntry `json:"running_entry,omitempty"`
		Date         string    `json:"date"`
		TodayEntries int       `json:"today_entries"`
		TodayHours   float64   `json:"today_hours"`
	}{
		Running:      len(runningEntries) > 0,
		RunningEntry: nil,
		Date:         todayStart().Format(dateFormat),
		TodayEntries: len(todayEntries),
		TodayHours:   billableHours(todayEntries),
	}

	if len(runningEntries) > 0 {
		entry := toAPIEntry(runningEntries[0])
		response.RunningEntry = &entry
	}

	writeAPIJSON(writer, http.StatusOK, response)
}

// startTimerRequest is the JSON body accepted by handleAPIStartTimer.
type startTimerRequest struct {
	Description string `json:"description"`
	Date        string `json:"date"` // optional, YYYY-MM-DD, defaults to today
}

// parseStartTimerRequest decodes and validates the start-timer request body.
func parseStartTimerRequest(req *http.Request) (string, time.Time, error) {
	var body startTimerRequest

	err := json.NewDecoder(http.MaxBytesReader(nil, req.Body, maxAPIBodySize)).Decode(&body)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("%w: %w", errInvalidJSONBody, err)
	}

	body.Description = strings.TrimSpace(body.Description)
	if body.Description == "" {
		return "", time.Time{}, errDescriptionRequired
	}

	date := todayStart()

	if body.Date != "" {
		date, err = time.Parse(dateFormat, body.Date)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("invalid date: %w", err)
		}
	}

	return body.Description, date, nil
}

// handleAPIStartTimer creates a new entry and starts its timer, stopping any
// other running timers.
func (a *App) handleAPIStartTimer(writer http.ResponseWriter, req *http.Request) {
	user := requireAPIUser(writer, req)
	if user == nil {
		return
	}

	description, date, err := parseStartTimerRequest(req)
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest,
			`invalid request: expected JSON like {"description": "task name", "date": "2026-03-02"} `+
				"(date is optional and defaults to today): "+err.Error())

		return
	}

	ctx := req.Context()
	stoppedEntries := a.stopRunningEntries(ctx, user.ID)

	entry, err := a.createEntry(ctx, user.ID, description, date)
	if err != nil {
		log.Printf("Error creating entry: %v", err)
		writeAPIError(writer, http.StatusInternalServerError, "internal server error")

		return
	}

	writeAPIJSON(writer, http.StatusCreated, struct {
		Started apiEntry   `json:"started"`
		Stopped []apiEntry `json:"stopped"`
	}{
		Started: toAPIEntry(entry),
		Stopped: toAPIEntries(stoppedEntries),
	})
}

// handleAPIStopTimer stops all running timers of the user.
func (a *App) handleAPIStopTimer(writer http.ResponseWriter, req *http.Request) {
	user := requireAPIUser(writer, req)
	if user == nil {
		return
	}

	stoppedEntries := a.stopRunningEntries(req.Context(), user.ID)

	writeAPIJSON(writer, http.StatusOK, struct {
		Stopped []apiEntry `json:"stopped"`
	}{
		Stopped: toAPIEntries(stoppedEntries),
	})
}

// apiDateRange parses the optional from/to query parameters (inclusive),
// defaulting to today.
func apiDateRange(req *http.Request) (time.Time, time.Time, error) {
	fromDate := todayStart()
	toDate := fromDate

	var err error

	if from := req.URL.Query().Get("from"); from != "" {
		fromDate, err = time.Parse(dateFormat, from)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid 'from' date: %w", err)
		}
	}

	if to := req.URL.Query().Get("to"); to != "" {
		toDate, err = time.Parse(dateFormat, to)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid 'to' date: %w", err)
		}
	}

	return fromDate, toDate, nil
}

// handleAPIEntries lists entries in a date range (default: today).
func (a *App) handleAPIEntries(writer http.ResponseWriter, req *http.Request) {
	user := requireAPIUser(writer, req)
	if user == nil {
		return
	}

	fromDate, toDate, err := apiDateRange(req)
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest,
			"invalid 'from' or 'to' query parameter; expected YYYY-MM-DD: "+err.Error())

		return
	}

	entries, err := a.store.ListEntriesInRange(req.Context(), user.ID, fromDate, toDate.AddDate(0, 0, 1))
	if err != nil {
		log.Printf("Error listing entries: %v", err)
		writeAPIError(writer, http.StatusInternalServerError, "internal server error")

		return
	}

	writeAPIJSON(writer, http.StatusOK, struct {
		From    string     `json:"from"`
		To      string     `json:"to"`
		Entries []apiEntry `json:"entries"`
	}{
		From:    fromDate.Format(dateFormat),
		To:      toDate.Format(dateFormat),
		Entries: toAPIEntries(entries),
	})
}

// updateEntryRequest is the JSON body accepted by handleAPIUpdateEntry.
// Pointer fields distinguish "not provided" from zero values.
type updateEntryRequest struct {
	Description *string `json:"description"`
	Duration    *string `json:"duration"` // e.g. "1:30" or "1.5" (hours)
	Billable    *bool   `json:"billable"`
	Date        *string `json:"date"` // YYYY-MM-DD
}

// applyEntryUpdate applies the requested changes to the entry.
func applyEntryUpdate(entry *TimeEntry, body updateEntryRequest) error {
	if body.Description == nil && body.Duration == nil && body.Billable == nil && body.Date == nil {
		return errNoFieldsToUpdate
	}

	if body.Description != nil {
		description := strings.TrimSpace(*body.Description)
		if description == "" {
			return errDescriptionRequired
		}

		entry.Description = description
	}

	if body.Billable != nil {
		entry.Billable = *body.Billable
	}

	if body.Date != nil {
		date, err := time.Parse(dateFormat, *body.Date)
		if err != nil {
			return fmt.Errorf("invalid date: %w", err)
		}

		entry.Date = date
	}

	return applyDurationUpdate(entry, body.Duration)
}

// applyDurationUpdate sets a manual duration on a stopped entry.
func applyDurationUpdate(entry *TimeEntry, durationText *string) error {
	if durationText == nil {
		return nil
	}

	if entry.IsRunning {
		return errEditRunningEntry
	}

	duration, err := parseDuration(*durationText)
	if err != nil {
		return fmt.Errorf("invalid duration: %w", err)
	}

	setManualDuration(entry, duration)

	return nil
}

// handleAPIUpdateEntry updates fields of an existing entry.
func (a *App) handleAPIUpdateEntry(writer http.ResponseWriter, req *http.Request) {
	user := requireAPIUser(writer, req)
	if user == nil {
		return
	}

	entryID, ok := parseAPIEntryID(writer, req)
	if !ok {
		return
	}

	var body updateEntryRequest

	err := json.NewDecoder(http.MaxBytesReader(nil, req.Body, maxAPIBodySize)).Decode(&body)
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest,
			`invalid request: expected JSON like `+
				`{"description": "task", "duration": "1:30", "billable": false, "date": "2026-03-02"} `+
				"(all fields optional): "+err.Error())

		return
	}

	ctx := req.Context()

	entry, err := a.store.GetEntry(ctx, user.ID, entryID)
	if err != nil {
		writeAPIError(writer, http.StatusNotFound, "entry not found")

		return
	}

	err = applyEntryUpdate(&entry, body)
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, err.Error())

		return
	}

	err = a.store.UpdateEntry(ctx, entry)
	if err != nil {
		log.Printf("Error updating entry: %v", err)
		writeAPIError(writer, http.StatusInternalServerError, "internal server error")

		return
	}

	writeAPIJSON(writer, http.StatusOK, struct {
		Updated apiEntry `json:"updated"`
	}{Updated: toAPIEntry(entry)})
}

// handleAPIDeleteEntry deletes an entry and returns it as a receipt.
func (a *App) handleAPIDeleteEntry(writer http.ResponseWriter, req *http.Request) {
	user := requireAPIUser(writer, req)
	if user == nil {
		return
	}

	entryID, ok := parseAPIEntryID(writer, req)
	if !ok {
		return
	}

	ctx := req.Context()

	entry, err := a.store.GetEntry(ctx, user.ID, entryID)
	if err != nil {
		writeAPIError(writer, http.StatusNotFound, "entry not found")

		return
	}

	err = a.deleteEntry(ctx, user.ID, entryID)
	if err != nil {
		log.Printf("Error deleting entry: %v", err)
		writeAPIError(writer, http.StatusInternalServerError, "internal server error")

		return
	}

	writeAPIJSON(writer, http.StatusOK, struct {
		Deleted apiEntry `json:"deleted"`
	}{Deleted: toAPIEntry(entry)})
}

// handleAPIExport exports a month (?month=YYYY-MM, default: current month) as
// Kimai-compatible JSON.
func (a *App) handleAPIExport(writer http.ResponseWriter, req *http.Request) {
	user := requireAPIUser(writer, req)
	if user == nil {
		return
	}

	viewDate := todayStart()

	if month := req.URL.Query().Get("month"); month != "" {
		var err error

		viewDate, err = time.Parse(monthFormat, month)
		if err != nil {
			writeAPIError(writer, http.StatusBadRequest,
				"invalid 'month' query parameter; expected YYYY-MM: "+err.Error())

			return
		}
	}

	monthEntries := a.getMonthEntries(req.Context(), user.ID, viewDate.Year(), viewDate.Month())
	a.writeKimaiExport(writer, monthEntries, viewDate.Format(monthFormat))
}
