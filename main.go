// Command punchcard is a small self-hosted time tracking web application
// with OIDC authentication and Kimai-compatible JSON export.
package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/joho/godotenv"
	_ "github.com/mattn/go-sqlite3"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

const (
	daysPerWeek      = 7
	minutesPerHour   = 60
	secondsPerMinute = 60

	// Bar chart rendering.
	maxBarHeight      = 60  // maximum bar height in pixels
	minBarHeight      = 2   // minimum bar height for visibility
	minScaleThreshold = 1.0 // hours threshold for proportional scaling
	pixelsPerHour     = 20  // linear scale used below the threshold

	// smallHoursThreshold is the point below which hours are shown as minutes.
	smallHoursThreshold = 0.05

	// manualEntryEndHour anchors manually edited durations at 17:00 local time.
	manualEntryEndHour = 17

	// clockPartCount is the number of fields in the H:MM duration format.
	clockPartCount = 2

	// maxDurationHours caps manually entered durations.
	maxDurationHours = 24

	// readHeaderTimeout protects the HTTP server from slowloris attacks.
	readHeaderTimeout = 10 * time.Second

	// sessionCleanupInterval is how often expired sessions are purged.
	sessionCleanupInterval = time.Hour

	dateFormat  = "2006-01-02"
	monthFormat = "2006-01"
	kimaiFormat = "2006-01-02T15:04:05"
)

// Static errors for user-facing validation failures.
var (
	errEntryNotFound   = errors.New("entry not found or access denied")
	errUnparsableDate  = errors.New("unable to parse date")
	errEmptyDuration   = errors.New("empty time")
	errInvalidClock    = errors.New("invalid format - use H:MM (e.g., 1:30)")
	errInvalidHours    = errors.New("invalid hours")
	errInvalidMinutes  = errors.New("invalid minutes")
	errClockOutOfRange = errors.New("hours must be 0-23, minutes must be 0-59")
	errInvalidDuration = errors.New("invalid format - use decimal number for hours (e.g., 0.25, 1.5) or H:MM")
	errDurationTooLong = errors.New("hours must be between 0 and 24")
)

// TimeEntry is a single tracked task on a given date.
type TimeEntry struct {
	ID          int       `json:"id"`
	Description string    `json:"description"`
	Date        time.Time `json:"date"`
	StartTime   time.Time `json:"start_time"`
	EndTime     time.Time `json:"end_time"`
	IsRunning   bool      `json:"is_running"`
	Billable    bool      `json:"billable"`
}

// Title returns the first line of the description.
func (e TimeEntry) Title() string {
	lines := strings.Split(e.Description, "\n")
	if len(lines) > 0 {
		return strings.TrimSpace(lines[0])
	}

	return e.Description
}

// DescriptionLines returns the non-empty description lines after the title.
func (e TimeEntry) DescriptionLines() []string {
	lines := strings.Split(e.Description, "\n")
	if len(lines) <= 1 {
		return nil
	}

	var result []string

	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}

	return result
}

// Duration returns the tracked duration; running entries count up to now.
func (e TimeEntry) Duration() time.Duration {
	if e.IsRunning {
		if e.StartTime.IsZero() {
			return 0
		}

		return max(time.Since(e.StartTime), 0)
	}

	if e.EndTime.IsZero() || e.StartTime.IsZero() {
		return 0
	}

	return max(e.EndTime.Sub(e.StartTime), 0)
}

// DurationString formats the duration as HH:MM:SS.
func (e TimeEntry) DurationString() string {
	duration := e.Duration()
	if duration < 0 {
		return "00:00:00"
	}

	hours := int(duration.Hours())
	minutes := int(duration.Minutes()) % minutesPerHour
	seconds := int(duration.Seconds()) % secondsPerMinute

	return fmt.Sprintf("%02d:%02d:%02d", hours, minutes, seconds)
}

func todayStart() time.Time {
	now := time.Now()

	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
}

func isSameDay(date1, date2 time.Time) bool {
	y1, m1, d1 := date1.Date()
	y2, m2, d2 := date2.Date()

	return y1 == y2 && m1 == m2 && d1 == d2
}

func formatHours(hours float64) string {
	if hours == 0 {
		return "0.0h"
	}

	if hours < smallHoursThreshold {
		minutes := int(hours * minutesPerHour)
		if minutes < 1 {
			return "<1m"
		}

		return fmt.Sprintf("%dm", minutes)
	}

	return fmt.Sprintf("%.1fh", hours)
}

func parseDate(dateStr string) (time.Time, error) {
	formats := []string{dateFormat, "2006-01-02T15:04:05Z", time.RFC3339}
	for _, format := range formats {
		date, err := time.Parse(format, dateStr)
		if err == nil {
			return date, nil
		}
	}

	return time.Time{}, fmt.Errorf("%w: %s", errUnparsableDate, dateStr)
}

// combineDateTimeRange takes the entry's date and the original start/end times,
// and returns adjusted begin/end times anchored to the entry's date while preserving
// the original duration. This handles midnight-crossing entries correctly.
func combineDateTimeRange(date, start, end time.Time) (time.Time, time.Time) {
	begin := time.Date(date.Year(), date.Month(), date.Day(),
		start.Hour(), start.Minute(), start.Second(), 0, start.Location())

	// Preserve the original duration rather than combining date+time independently,
	// which would break for entries that cross midnight.
	duration := end.Sub(start)

	return begin, begin.Add(duration)
}

// parseDuration parses simple time formats into time.Duration
// Supports: "2" (2 hours), "1:30" (1 hour 30 minutes).
func parseDuration(timeStr string) (time.Duration, error) {
	timeStr = strings.TrimSpace(timeStr)
	if timeStr == "" {
		return 0, errEmptyDuration
	}

	if strings.Contains(timeStr, ":") {
		return parseClockDuration(timeStr)
	}

	// Single number = hours (can be decimal)
	hours, err := strconv.ParseFloat(timeStr, 64)
	if err != nil {
		return 0, errInvalidDuration
	}

	if hours < 0 || hours > maxDurationHours {
		return 0, errDurationTooLong
	}

	return time.Duration(hours * float64(time.Hour)), nil
}

// parseClockDuration parses the H:MM duration format.
func parseClockDuration(timeStr string) (time.Duration, error) {
	parts := strings.Split(timeStr, ":")
	if len(parts) != clockPartCount {
		return 0, errInvalidClock
	}

	hours, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, errInvalidHours
	}

	minutes, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, errInvalidMinutes
	}

	if minutes >= minutesPerHour || hours < 0 || minutes < 0 || hours >= maxDurationHours {
		return 0, errClockOutOfRange
	}

	return time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute, nil
}

// App bundles the database, templates, auth service, and configuration.
type App struct {
	db        *sql.DB
	templates *template.Template
	auth      *AuthService
	config    Config
}

// NewApp loads configuration and wires up the database, templates, and auth.
func NewApp() *App {
	config := LoadConfig()
	tmpl := template.Must(template.New("").Funcs(templateFuncs()).ParseFS(templateFS, "templates/*.html"))

	database, err := initDatabase(context.Background(), config.DatabaseURL)
	if err != nil {
		log.Fatal("Failed to initialize database:", err)
	}

	err = config.ValidateOIDCConfig()
	if err != nil {
		log.Fatal("OIDC configuration required:", err)
	}

	authService, err := NewAuthService(database, config.OIDC)
	if err != nil {
		log.Fatal("Failed to initialize auth service:", err)
	}

	log.Printf("OIDC authentication enabled with issuer: %s", config.OIDC.IssuerURL)

	return &App{
		db:        database,
		templates: tmpl,
		auth:      authService,
		config:    config,
	}
}

func (a *App) getEntriesForDate(ctx context.Context, userID int, date time.Time) []TimeEntry {
	dayStart := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, date.Location())
	dayEnd := dayStart.AddDate(0, 0, 1)

	query := `
		SELECT id, description, date, start_time, end_time, is_running, billable 
		FROM time_entries 
		WHERE user_id = ? AND date >= ? AND date < ?
		ORDER BY start_time DESC
	`

	return a.queryEntries(ctx, query, userID, dayStart.Format(dateFormat), dayEnd.Format(dateFormat))
}

func (a *App) getMonthEntries(ctx context.Context, userID int, year int, month time.Month) []TimeEntry {
	firstDay := time.Date(year, month, 1, 0, 0, 0, 0, time.Now().Location())
	nextMonth := firstDay.AddDate(0, 1, 0)

	query := `
		SELECT id, description, date, start_time, end_time, is_running, billable 
		FROM time_entries 
		WHERE user_id = ? AND date >= ? AND date < ?
		ORDER BY start_time ASC
	`

	return a.queryEntries(ctx, query, userID, firstDay.Format(dateFormat), nextMonth.Format(dateFormat))
}

// queryEntries runs a query returning time entry rows and scans them,
// skipping rows that fail to scan.
func (a *App) queryEntries(ctx context.Context, query string, args ...any) []TimeEntry {
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		log.Printf("Error querying entries: %v", err)

		return []TimeEntry{}
	}
	defer func() {
		closeErr := rows.Close()
		if closeErr != nil {
			log.Printf("Error closing rows: %v", closeErr)
		}
	}()

	var entries []TimeEntry

	for rows.Next() {
		entry, err := scanTimeEntry(rows)
		if err != nil {
			log.Printf("Error scanning entry: %v", err)

			continue
		}

		entries = append(entries, entry)
	}

	rowsErr := rows.Err()
	if rowsErr != nil {
		log.Printf("Error iterating entries: %v", rowsErr)
	}

	return entries
}

// scanTimeEntry scans one row of the time_entries table.
func scanTimeEntry(rows *sql.Rows) (TimeEntry, error) {
	var (
		entry                      TimeEntry
		dateStr                    string
		startTimeUnix, endTimeUnix sql.NullInt64
	)

	err := rows.Scan(&entry.ID, &entry.Description, &dateStr,
		&startTimeUnix, &endTimeUnix, &entry.IsRunning, &entry.Billable)
	if err != nil {
		return TimeEntry{}, fmt.Errorf("failed to scan entry: %w", err)
	}

	entry.Date, err = parseDate(dateStr)
	if err != nil {
		return TimeEntry{}, err
	}

	if startTimeUnix.Valid {
		entry.StartTime = time.Unix(startTimeUnix.Int64, 0)
	}

	if endTimeUnix.Valid {
		entry.EndTime = time.Unix(endTimeUnix.Int64, 0)
	}

	return entry, nil
}

func (a *App) createEntry(ctx context.Context, userID int, description string, date time.Time) (TimeEntry, error) {
	query := `
		INSERT INTO time_entries (user_id, description, date, start_time, is_running, billable)
		VALUES (?, ?, ?, ?, ?, ?)
	`

	now := time.Now()

	// New entries start running and billable.
	result, err := a.db.ExecContext(ctx, query, userID, description, date.Format(dateFormat), now.Unix(), true, true)
	if err != nil {
		return TimeEntry{}, fmt.Errorf("failed to insert entry: %w", err)
	}

	newID, err := result.LastInsertId()
	if err != nil {
		return TimeEntry{}, fmt.Errorf("failed to get inserted entry ID: %w", err)
	}

	return TimeEntry{
		ID:          int(newID),
		Description: description,
		Date:        date,
		StartTime:   now,
		EndTime:     time.Time{},
		IsRunning:   true,
		Billable:    true,
	}, nil
}

func (a *App) updateEntry(ctx context.Context, entry TimeEntry) error {
	query := `
		UPDATE time_entries 
		SET description = ?, start_time = ?, end_time = ?, is_running = ?, billable = ?
		WHERE id = ?
	`

	var startTime, endTime any
	if !entry.StartTime.IsZero() {
		startTime = entry.StartTime.Unix()
	}

	if !entry.EndTime.IsZero() {
		endTime = entry.EndTime.Unix()
	}

	_, err := a.db.ExecContext(ctx, query,
		entry.Description, startTime, endTime, entry.IsRunning, entry.Billable, entry.ID)
	if err != nil {
		return fmt.Errorf("failed to update entry: %w", err)
	}

	return nil
}

func (a *App) getEntryByID(ctx context.Context, userID, entryID int) (TimeEntry, error) {
	query := `
		SELECT id, description, date, start_time, end_time, is_running, billable 
		FROM time_entries 
		WHERE id = ? AND user_id = ?
	`

	var (
		entry                      TimeEntry
		dateStr                    string
		startTimeUnix, endTimeUnix sql.NullInt64
	)

	err := a.db.QueryRowContext(ctx, query, entryID, userID).Scan(&entry.ID, &entry.Description, &dateStr,
		&startTimeUnix, &endTimeUnix, &entry.IsRunning, &entry.Billable)
	if err != nil {
		return TimeEntry{}, fmt.Errorf("failed to look up entry: %w", err)
	}

	entry.Date, err = parseDate(dateStr)
	if err != nil {
		return TimeEntry{}, err
	}

	if startTimeUnix.Valid {
		entry.StartTime = time.Unix(startTimeUnix.Int64, 0)
	}

	if endTimeUnix.Valid {
		entry.EndTime = time.Unix(endTimeUnix.Int64, 0)
	}

	return entry, nil
}

func (a *App) deleteEntry(ctx context.Context, userID, entryID int) error {
	result, err := a.db.ExecContext(ctx, `DELETE FROM time_entries WHERE id = ? AND user_id = ?`, entryID, userID)
	if err != nil {
		return fmt.Errorf("failed to delete entry: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check deleted rows: %w", err)
	}

	if rowsAffected == 0 {
		return errEntryNotFound
	}

	return nil
}

func (a *App) stopRunningEntries(ctx context.Context, userID int) []TimeEntry {
	// Collect all running entries first, then update them with the rows cursor closed.
	query := `
		SELECT id, description, date, start_time, end_time, is_running, billable 
		FROM time_entries 
		WHERE user_id = ? AND is_running = true
	`
	runningEntries := a.queryEntries(ctx, query, userID)

	var stoppedEntries []TimeEntry

	now := time.Now()

	for _, entry := range runningEntries {
		entry.IsRunning = false
		entry.EndTime = now

		err := a.updateEntry(ctx, entry)
		if err != nil {
			log.Printf("Error stopping entry: %v", err)

			continue
		}

		stoppedEntries = append(stoppedEntries, entry)
	}

	return stoppedEntries
}

func (a *App) hasRunningEntry(ctx context.Context, userID int) (bool, error) {
	var exists int

	err := a.db.QueryRowContext(ctx,
		`SELECT 1 FROM time_entries WHERE user_id = ? AND is_running = true LIMIT 1`, userID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("failed to check running entries: %w", err)
	}

	return true, nil
}

// toggleEntry starts or stops the given entry. When starting, all other
// running entries of the user are stopped and returned.
func (a *App) toggleEntry(ctx context.Context, userID, entryID int) (TimeEntry, []TimeEntry, error) {
	entry, err := a.getEntryByID(ctx, userID, entryID)
	if err != nil {
		return TimeEntry{}, nil, err
	}

	var stoppedEntries []TimeEntry

	if entry.IsRunning {
		entry.IsRunning = false
		entry.EndTime = time.Now()
	} else {
		stoppedEntries = a.stopRunningEntries(ctx, userID)

		// Preserve time already accumulated before the entry was stopped by
		// shifting the start time into the past.
		var accumulatedTime time.Duration
		if !entry.StartTime.IsZero() && !entry.EndTime.IsZero() {
			accumulatedTime = entry.EndTime.Sub(entry.StartTime)
		}

		entry.IsRunning = true
		entry.StartTime = time.Now().Add(-accumulatedTime)
		entry.EndTime = time.Time{}
	}

	err = a.updateEntry(ctx, entry)
	if err != nil {
		return TimeEntry{}, nil, err
	}

	return entry, stoppedEntries, nil
}

// DayStats describes one bar of the week chart.
type DayStats struct {
	DayName    string
	Date       time.Time
	DateShort  string
	TotalHours float64
	BarHeight  int
	IsToday    bool
	IsViewDay  bool
}

// MonthDay describes one cell of the month calendar.
type MonthDay struct {
	Date       time.Time
	DayNumber  int
	IsToday    bool
	IsInMonth  bool
	TotalHours float64
	EntryCount int
	FirstEntry string // First entry title for display
	HasEntries bool
}

// MonthStats aggregates a month for the calendar view.
type MonthStats struct {
	Year         int
	Month        time.Month
	MonthName    string
	Days         []MonthDay
	TotalHours   float64
	TotalEntries int
	PrevMonthURL string
	NextMonthURL string
}

// billableHours sums the durations of billable entries.
func billableHours(entries []TimeEntry) float64 {
	var total time.Duration

	for _, entry := range entries {
		if entry.Billable {
			total += entry.Duration()
		}
	}

	return total.Hours()
}

// weekTotal sums the hours of a week's day stats.
func weekTotal(stats []DayStats) float64 {
	total := 0.0
	for _, day := range stats {
		total += day.TotalHours
	}

	return total
}

// barHeightFor converts a day's hours into a bar height in pixels.
func barHeightFor(hours, maxHours float64) int {
	if hours <= 0 {
		return 0
	}

	var height int
	if maxHours < minScaleThreshold {
		height = int(hours * pixelsPerHour)
	} else {
		height = int(hours / maxHours * maxBarHeight)
	}

	return min(max(height, minBarHeight), maxBarHeight)
}

func (a *App) getWeekStats(ctx context.Context, userID int, viewDate time.Time) []DayStats {
	// Find Monday of the week containing viewDate
	weekday := int(viewDate.Weekday())
	if weekday == 0 { // Sunday
		weekday = daysPerWeek
	}

	monday := viewDate.AddDate(0, 0, -(weekday - 1))
	today := time.Now()

	weekStats := make([]DayStats, 0, daysPerWeek)
	maxHours := 0.0

	for dayIndex := range daysPerWeek {
		day := monday.AddDate(0, 0, dayIndex)
		totalHours := billableHours(a.getEntriesForDate(ctx, userID, day))
		maxHours = max(maxHours, totalHours)

		weekStats = append(weekStats, DayStats{
			DayName:    day.Format("Mon"),
			Date:       day,
			DateShort:  day.Format("02"),
			TotalHours: totalHours,
			BarHeight:  0,
			IsToday:    isSameDay(day, today),
			IsViewDay:  isSameDay(day, viewDate),
		})
	}

	// Bar heights depend on the week's maximum, so compute them in a second pass.
	for dayIndex := range weekStats {
		weekStats[dayIndex].BarHeight = barHeightFor(weekStats[dayIndex].TotalHours, maxHours)
	}

	return weekStats
}

// monthGridRange returns the first and last day of the calendar grid for a
// month: the grid starts on a Sunday and ends on a Saturday.
func monthGridRange(firstDay, lastDay time.Time) (time.Time, time.Time) {
	startDate := firstDay
	for startDate.Weekday() != time.Sunday {
		startDate = startDate.AddDate(0, 0, -1)
	}

	endDate := lastDay
	for endDate.Weekday() != time.Saturday {
		endDate = endDate.AddDate(0, 0, 1)
	}

	return startDate, endDate
}

func (a *App) getMonthStats(ctx context.Context, userID int, year int, month time.Month) MonthStats {
	firstDay := time.Date(year, month, 1, 0, 0, 0, 0, time.Now().Location())
	lastDay := firstDay.AddDate(0, 1, 0).AddDate(0, 0, -1)
	startDate, endDate := monthGridRange(firstDay, lastDay)

	var (
		monthDays    []MonthDay
		totalHours   float64
		totalEntries int
	)

	today := time.Now()

	for current := startDate; current.Before(endDate.AddDate(0, 0, 1)); current = current.AddDate(0, 0, 1) {
		dayEntries := a.getEntriesForDate(ctx, userID, current)
		dayHours := billableHours(dayEntries)
		entryCount := len(dayEntries)

		var firstEntryTitle string
		if len(dayEntries) > 0 {
			firstEntryTitle = dayEntries[0].Title()
		}

		monthDays = append(monthDays, MonthDay{
			Date:       current,
			DayNumber:  current.Day(),
			IsToday:    isSameDay(current, today),
			IsInMonth:  current.Month() == month,
			TotalHours: dayHours,
			EntryCount: entryCount,
			FirstEntry: firstEntryTitle,
			HasEntries: entryCount > 0,
		})

		// Only count days in the current month for totals
		if current.Month() == month {
			totalHours += dayHours
			totalEntries += entryCount
		}
	}

	return MonthStats{
		Year:         year,
		Month:        month,
		MonthName:    month.String(),
		Days:         monthDays,
		TotalHours:   totalHours,
		TotalEntries: totalEntries,
		PrevMonthURL: "/month/" + firstDay.AddDate(0, -1, 0).Format(monthFormat),
		NextMonthURL: "/month/" + firstDay.AddDate(0, 1, 0).Format(monthFormat),
	}
}

// writeString writes s to the response, logging write failures.
func writeString(writer http.ResponseWriter, s string) {
	_, err := io.WriteString(writer, s)
	if err != nil {
		log.Printf("Error writing response: %v", err)
	}
}

func (a *App) writeWeekChartUpdate(ctx context.Context, writer http.ResponseWriter, userID int, viewDate time.Time) {
	var builder strings.Builder

	builder.WriteString(`<div hx-swap-oob="innerHTML:.chart-container">`)

	for _, stat := range a.getWeekStats(ctx, userID, viewDate) {
		builder.WriteString(`<div class="day-bar`)

		if stat.IsToday {
			builder.WriteString(` today`)
		}

		if stat.IsViewDay {
			builder.WriteString(` selected`)
		}

		fmt.Fprintf(&builder, `" onclick="window.location.href='%s'" title="%s, %s: %s">`,
			stat.Date.Format("/"+dateFormat),
			stat.DayName,
			stat.Date.Format(dateFormat),
			formatHours(stat.TotalHours))
		builder.WriteString(`<div class="hours-label">`)

		if stat.TotalHours > 0.0 {
			builder.WriteString(formatHours(stat.TotalHours))
		}

		builder.WriteString(`</div>`)
		fmt.Fprintf(&builder, `<div class="bar" style="height: %dpx;"></div>`, stat.BarHeight)
		fmt.Fprintf(&builder,
			`<div class="day-label"><div class="day-name">%s</div><div class="day-date">%s</div></div></div>`,
			stat.DayName, stat.DateShort)
	}

	builder.WriteString(`</div>`)
	writeString(writer, builder.String())
}

func (a *App) writeHeaderTotalsUpdate(ctx context.Context, writer http.ResponseWriter, userID int, viewDate time.Time) {
	weekHours := weekTotal(a.getWeekStats(ctx, userID, viewDate))
	monthStats := a.getMonthStats(ctx, userID, viewDate.Year(), viewDate.Month())

	const weekLink = `<a href="/" class="week-hours" id="week-hours" title="Go to today" ` +
		`hx-swap-oob="outerHTML:#week-hours">This week: %s</a>`

	const monthLink = `<a href="/month/%s" class="month-hours" id="month-hours" title="Go to month view" ` +
		`hx-swap-oob="outerHTML:#month-hours">This month: %s</a>`

	writeString(writer, fmt.Sprintf(weekLink, formatHours(weekHours)))
	writeString(writer, fmt.Sprintf(monthLink, viewDate.Format(monthFormat), formatHours(monthStats.TotalHours)))
}

// requireUser returns the authenticated user or writes a 401 response.
func requireUser(writer http.ResponseWriter, req *http.Request) *User {
	user := GetUserFromContext(req)
	if user == nil {
		http.Error(writer, "User not found", http.StatusUnauthorized)
	}

	return user
}

// parseDateParam parses the {date} route variable.
func parseDateParam(writer http.ResponseWriter, req *http.Request) (time.Time, bool) {
	date, err := time.Parse(dateFormat, mux.Vars(req)["date"])
	if err != nil {
		http.Error(writer, "Invalid date. Please use format YYYY-MM-DD with a valid date (e.g., 2025-03-11)",
			http.StatusBadRequest)

		return time.Time{}, false
	}

	return date, true
}

// parseMonthParam parses the {month} route variable.
func parseMonthParam(writer http.ResponseWriter, req *http.Request) (time.Time, bool) {
	month, err := time.Parse(monthFormat, mux.Vars(req)["month"])
	if err != nil {
		http.Error(writer, "Invalid month. Please use format YYYY-MM (e.g., 2026-03)", http.StatusBadRequest)

		return time.Time{}, false
	}

	return month, true
}

// parseEntryIDParam parses the {id} route variable.
func parseEntryIDParam(writer http.ResponseWriter, req *http.Request) (int, bool) {
	entryID, err := strconv.Atoi(mux.Vars(req)["id"])
	if err != nil {
		http.Error(writer, "Invalid ID", http.StatusBadRequest)

		return 0, false
	}

	return entryID, true
}

// renderEntryRow renders a single time entry row.
func (a *App) renderEntryRow(writer http.ResponseWriter, entry TimeEntry) error {
	writer.Header().Set("Content-Type", "text/html")

	err := a.templates.ExecuteTemplate(writer, "time_entry.html", entry)
	if err != nil {
		log.Printf("Error executing template: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return fmt.Errorf("failed to render entry: %w", err)
	}

	return nil
}

// renderEntryUpdates renders an entry row plus out-of-band updates for
// stopped entries, the week chart, and the header totals.
func (a *App) renderEntryUpdates(ctx context.Context, writer http.ResponseWriter,
	userID int, viewDate time.Time, entry TimeEntry, stoppedEntries []TimeEntry,
) {
	err := a.renderEntryRow(writer, entry)
	if err != nil {
		return
	}

	for _, stoppedEntry := range stoppedEntries {
		writeString(writer, fmt.Sprintf(`<div hx-swap-oob="outerHTML:#entry-%d">`, stoppedEntry.ID))

		err := a.templates.ExecuteTemplate(writer, "time_entry.html", stoppedEntry)
		if err != nil {
			log.Printf("Error executing template for stopped entry: %v", err)

			continue
		}

		writeString(writer, `</div>`)
	}

	a.writeWeekChartUpdate(ctx, writer, userID, viewDate)
	a.writeHeaderTotalsUpdate(ctx, writer, userID, viewDate)
}

func (a *App) handleIndex(writer http.ResponseWriter, req *http.Request) {
	// Redirect root to today's date
	http.Redirect(writer, req, "/"+todayStart().Format(dateFormat), http.StatusTemporaryRedirect)
}

func (a *App) handleDateView(writer http.ResponseWriter, req *http.Request) {
	viewDate, validDate := parseDateParam(writer, req)
	if !validDate {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	ctx := req.Context()
	dateEntries := a.getEntriesForDate(ctx, user.ID, viewDate)
	weekStats := a.getWeekStats(ctx, user.ID, viewDate)
	monthStats := a.getMonthStats(ctx, user.ID, viewDate.Year(), viewDate.Month())

	data := struct {
		Entries    []TimeEntry
		ViewDate   time.Time
		DayName    string
		DateISO    string
		PrevDayURL string
		NextDayURL string
		HasEntries bool
		IsToday    bool
		WeekStats  []DayStats
		MonthURL   string
		WeekHours  float64
		MonthHours float64
		User       *User
		Snowflakes bool
	}{
		Entries:    dateEntries,
		ViewDate:   viewDate,
		DayName:    viewDate.Format("Monday"),
		DateISO:    viewDate.Format(dateFormat),
		PrevDayURL: "/" + viewDate.AddDate(0, 0, -1).Format(dateFormat),
		NextDayURL: "/" + viewDate.AddDate(0, 0, 1).Format(dateFormat),
		HasEntries: len(dateEntries) > 0,
		IsToday:    isSameDay(viewDate, time.Now()),
		WeekStats:  weekStats,
		MonthURL:   "/month/" + viewDate.Format(monthFormat),
		WeekHours:  weekTotal(weekStats),
		MonthHours: monthStats.TotalHours,
		User:       user,
		Snowflakes: a.config.Snowflakes,
	}

	err := a.templates.ExecuteTemplate(writer, "index.html", data)
	if err != nil {
		log.Printf("Error executing template: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)
	}
}

func (a *App) handleMonthView(writer http.ResponseWriter, req *http.Request) {
	viewDate, validMonth := parseMonthParam(writer, req)
	if !validMonth {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	ctx := req.Context()
	monthStats := a.getMonthStats(ctx, user.ID, viewDate.Year(), viewDate.Month())
	weekHours := weekTotal(a.getWeekStats(ctx, user.ID, time.Now()))

	data := struct {
		MonthStats MonthStats
		ViewDate   time.Time
		TodayURL   string
		WeekHours  float64
		MonthHours float64
		User       *User
	}{
		MonthStats: monthStats,
		ViewDate:   viewDate,
		TodayURL:   "/" + time.Now().Format(dateFormat),
		WeekHours:  weekHours,
		MonthHours: monthStats.TotalHours,
		User:       user,
	}

	err := a.templates.ExecuteTemplate(writer, "month.html", data)
	if err != nil {
		log.Printf("Error executing template: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)
	}
}

// KimaiTimeEntry represents a timesheet entry in Kimai format.
type KimaiTimeEntry struct {
	Project     int    `json:"project"`
	Activity    int    `json:"activity"`
	Begin       string `json:"begin"`
	End         string `json:"end,omitempty"`
	Description string `json:"description"`
	Tags        string `json:"tags,omitempty"`
	Billable    bool   `json:"billable"`
}

// toKimaiEntry converts a time entry into the Kimai import format.
func toKimaiEntry(entry TimeEntry) KimaiTimeEntry {
	kimaiEntry := KimaiTimeEntry{
		Project:     1, // Default project ID - users should modify this
		Activity:    1, // Default activity ID - users should modify this
		Begin:       "",
		End:         "",
		Description: entry.Description,
		Tags:        "",
		Billable:    entry.Billable,
	}

	if !entry.IsRunning && !entry.EndTime.IsZero() {
		beginTime, endTime := combineDateTimeRange(entry.Date, entry.StartTime, entry.EndTime)
		kimaiEntry.Begin = beginTime.Format(kimaiFormat)
		kimaiEntry.End = endTime.Format(kimaiFormat)

		return kimaiEntry
	}

	// Running entry: anchor start to entry date, no end time
	beginTime := time.Date(entry.Date.Year(), entry.Date.Month(), entry.Date.Day(),
		entry.StartTime.Hour(), entry.StartTime.Minute(), entry.StartTime.Second(), 0, entry.StartTime.Location())
	kimaiEntry.Begin = beginTime.Format(kimaiFormat)

	return kimaiEntry
}

// writeKimaiExport sends entries as a Kimai-compatible JSON download.
func (a *App) writeKimaiExport(writer http.ResponseWriter, entries []TimeEntry, name string) {
	kimaiEntries := make([]KimaiTimeEntry, 0, len(entries))
	for _, entry := range entries {
		kimaiEntries = append(kimaiEntries, toKimaiEntry(entry))
	}

	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "punchcard-export-"+name+".json"))

	err := json.NewEncoder(writer).Encode(kimaiEntries)
	if err != nil {
		log.Printf("Error encoding JSON: %v", err)
		http.Error(writer, "Failed to export data", http.StatusInternalServerError)
	}
}

func (a *App) handleMonthExport(writer http.ResponseWriter, req *http.Request) {
	viewDate, validMonth := parseMonthParam(writer, req)
	if !validMonth {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	monthEntries := a.getMonthEntries(req.Context(), user.ID, viewDate.Year(), viewDate.Month())
	a.writeKimaiExport(writer, monthEntries, viewDate.Format(monthFormat))
}

func (a *App) handleDateExport(writer http.ResponseWriter, req *http.Request) {
	viewDate, validDate := parseDateParam(writer, req)
	if !validDate {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	dateEntries := a.getEntriesForDate(req.Context(), user.ID, viewDate)
	a.writeKimaiExport(writer, dateEntries, viewDate.Format(dateFormat))
}

func (a *App) handleAddEntry(writer http.ResponseWriter, req *http.Request) {
	entryDate, validDate := parseDateParam(writer, req)
	if !validDate {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	description := req.FormValue("description")
	if description == "" {
		description = "Untitled Task"
	}

	ctx := req.Context()

	// Only one timer may run at a time, so stop the others before starting.
	stoppedEntries := a.stopRunningEntries(ctx, user.ID)

	dayStart := time.Date(entryDate.Year(), entryDate.Month(), entryDate.Day(), 0, 0, 0, 0, entryDate.Location())

	entry, err := a.createEntry(ctx, user.ID, description, dayStart)
	if err != nil {
		log.Printf("Error creating entry: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}

	a.renderEntryUpdates(ctx, writer, user.ID, entryDate, entry, stoppedEntries)
}

func (a *App) handleStartStop(writer http.ResponseWriter, req *http.Request) {
	viewDate, validDate := parseDateParam(writer, req)
	if !validDate {
		return
	}

	entryID, ok := parseEntryIDParam(writer, req)
	if !ok {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	ctx := req.Context()

	entry, stoppedEntries, err := a.toggleEntry(ctx, user.ID, entryID)
	if err != nil {
		log.Printf("Error toggling entry: %v", err)
		http.Error(writer, "Entry not found", http.StatusNotFound)

		return
	}

	a.renderEntryUpdates(ctx, writer, user.ID, viewDate, entry, stoppedEntries)
}

func (a *App) handleRunningStatus(writer http.ResponseWriter, req *http.Request) {
	user := requireUser(writer, req)
	if user == nil {
		return
	}

	running, err := a.hasRunningEntry(req.Context(), user.ID)
	if err != nil {
		log.Printf("Error checking running status: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}

	writer.Header().Set("Content-Type", "application/json")

	if running {
		writeString(writer, `{"running":true}`)
	} else {
		writeString(writer, `{"running":false}`)
	}
}

func (a *App) handleUpdateTimer(writer http.ResponseWriter, req *http.Request) {
	entryID, ok := parseEntryIDParam(writer, req)
	if !ok {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	entry, err := a.getEntryByID(req.Context(), user.ID, entryID)
	if err != nil {
		http.Error(writer, "Entry not found", http.StatusNotFound)

		return
	}

	writeString(writer, entry.DurationString())
}

func (a *App) handleEditTime(writer http.ResponseWriter, req *http.Request) {
	viewDate, validDate := parseDateParam(writer, req)
	if !validDate {
		return
	}

	entryID, ok := parseEntryIDParam(writer, req)
	if !ok {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	duration, err := parseDuration(req.FormValue("duration"))
	if err != nil {
		http.Error(writer,
			fmt.Sprintf("Invalid time format: %v. Use single number for hours (e.g., '2') or H:MM format (e.g., '1:30')", err),
			http.StatusBadRequest)

		return
	}

	ctx := req.Context()

	entry, err := a.getEntryByID(ctx, user.ID, entryID)
	if err != nil {
		http.Error(writer, "Entry not found", http.StatusNotFound)

		return
	}

	if entry.IsRunning {
		http.Error(writer, "Cannot edit time for running entry", http.StatusBadRequest)

		return
	}

	// Anchor the manual duration at 17:00 on the entry's date, start time = end - duration.
	endTime := time.Date(entry.Date.Year(), entry.Date.Month(), entry.Date.Day(),
		manualEntryEndHour, 0, 0, 0, time.Now().Location())
	entry.StartTime = endTime.Add(-duration)
	entry.EndTime = endTime

	err = a.updateEntry(ctx, entry)
	if err != nil {
		log.Printf("Error updating entry: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}

	a.renderEntryUpdates(ctx, writer, user.ID, viewDate, entry, nil)
}

func (a *App) handleEditDescription(writer http.ResponseWriter, req *http.Request) {
	entryID, ok := parseEntryIDParam(writer, req)
	if !ok {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	description := req.FormValue("description")
	if description == "" {
		http.Error(writer, "Description cannot be empty", http.StatusBadRequest)

		return
	}

	ctx := req.Context()

	entry, err := a.getEntryByID(ctx, user.ID, entryID)
	if err != nil {
		http.Error(writer, "Entry not found", http.StatusNotFound)

		return
	}

	entry.Description = description

	err = a.updateEntry(ctx, entry)
	if err != nil {
		log.Printf("Error updating entry: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}

	// renderEntryRow already reported the error to the client.
	_ = a.renderEntryRow(writer, entry)
}

func (a *App) handleToggleBillable(writer http.ResponseWriter, req *http.Request) {
	viewDate, validDate := parseDateParam(writer, req)
	if !validDate {
		return
	}

	entryID, ok := parseEntryIDParam(writer, req)
	if !ok {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	ctx := req.Context()

	entry, err := a.getEntryByID(ctx, user.ID, entryID)
	if err != nil {
		http.Error(writer, "Entry not found", http.StatusNotFound)

		return
	}

	entry.Billable = !entry.Billable

	err = a.updateEntry(ctx, entry)
	if err != nil {
		log.Printf("Error updating entry: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}

	a.renderEntryUpdates(ctx, writer, user.ID, viewDate, entry, nil)
}

func (a *App) handleDeleteEntry(writer http.ResponseWriter, req *http.Request) {
	viewDate, validDate := parseDateParam(writer, req)
	if !validDate {
		return
	}

	entryID, ok := parseEntryIDParam(writer, req)
	if !ok {
		return
	}

	user := requireUser(writer, req)
	if user == nil {
		return
	}

	ctx := req.Context()

	err := a.deleteEntry(ctx, user.ID, entryID)
	if err != nil {
		http.Error(writer, "Entry not found", http.StatusNotFound)

		return
	}

	writer.Header().Set("Content-Type", "text/html")

	// Show the empty state when the last entry of the day was deleted.
	if len(a.getEntriesForDate(ctx, user.ID, viewDate)) == 0 {
		dayText := "this day"
		if isSameDay(viewDate, time.Now()) {
			dayText = "today"
		}

		writeString(writer, fmt.Sprintf(`<div hx-swap-oob="innerHTML:#entries">
			<div class="empty-state" id="empty-state">
				<p>No time entries for %s yet. Add your first task above! 🚀</p>
			</div>
		</div>`, dayText))
	}

	a.writeWeekChartUpdate(ctx, writer, user.ID, viewDate)
	a.writeHeaderTotalsUpdate(ctx, writer, user.ID, viewDate)
}

// templateFuncs returns the helper functions available to templates.
func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"sub": func(a, b int) int {
			return a - b
		},
		"div": func(a, b float64) float64 {
			if b == 0 {
				return 0
			}

			return a / b
		},
		"fmtHours": formatHours,
		"workingDaysInMonth": func(year int, month time.Month) float64 {
			firstDay := time.Date(year, month, 1, 0, 0, 0, 0, time.Now().Location())
			lastDay := firstDay.AddDate(0, 1, 0).AddDate(0, 0, -1)

			workingDays := 0

			for day := firstDay; !day.After(lastDay); day = day.AddDate(0, 0, 1) {
				if day.Weekday() != time.Saturday && day.Weekday() != time.Sunday {
					workingDays++
				}
			}

			return float64(workingDays)
		},
	}
}

func initDatabase(ctx context.Context, databasePath string) (*sql.DB, error) {
	database, err := sql.Open("sqlite3", databasePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	err = createTables(ctx, database)
	if err != nil {
		return nil, err
	}

	return database, nil
}

func createTables(ctx context.Context, database *sql.DB) error {
	schema := `
	-- Users table for storing OIDC user information
	CREATE TABLE IF NOT EXISTS users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		oidc_subject TEXT UNIQUE NOT NULL,
		email TEXT NOT NULL,
		name TEXT NOT NULL,  -- Username (preferred_username or name claim)
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		last_login_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	
	-- Sessions table for managing user sessions
	CREATE TABLE IF NOT EXISTS sessions (
		id TEXT PRIMARY KEY,
		user_id INTEGER NOT NULL,
		expires_at DATETIME NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
	);
	
	-- Time entries table with user ownership
	CREATE TABLE IF NOT EXISTS time_entries (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		description TEXT NOT NULL,
		date DATE NOT NULL,
		start_time INTEGER,
		end_time INTEGER,
		is_running BOOLEAN DEFAULT FALSE,
		billable BOOLEAN DEFAULT TRUE,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
	);
	
	-- Create indexes for better performance
	CREATE INDEX IF NOT EXISTS idx_users_oidc_subject ON users(oidc_subject);
	CREATE INDEX IF NOT EXISTS idx_users_email ON users(email);
	CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);
	CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);
	CREATE INDEX IF NOT EXISTS idx_time_entries_user_id ON time_entries(user_id);
	CREATE INDEX IF NOT EXISTS idx_time_entries_user_date ON time_entries(user_id, date);
	CREATE INDEX IF NOT EXISTS idx_time_entries_date ON time_entries(date);
	CREATE INDEX IF NOT EXISTS idx_time_entries_running ON time_entries(is_running);
	`

	_, err := database.ExecContext(ctx, schema)
	if err != nil {
		return fmt.Errorf("failed to create tables: %w", err)
	}

	return nil
}

// newRouter wires up all HTTP routes.
func newRouter(app *App) (*mux.Router, error) {
	router := mux.NewRouter()

	// Serve static files (CSS, JS) from embedded filesystem
	staticSub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("failed to create static sub-filesystem: %w", err)
	}

	router.PathPrefix("/static/").Handler(http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))

	// Authentication routes (unprotected)
	router.HandleFunc("/login", app.handleLoginPage).Methods("GET")
	router.HandleFunc("/login/start", app.handleLogin).Methods("GET")
	router.HandleFunc("/callback", app.handleCallback).Methods("GET")
	router.HandleFunc("/logout", app.handleLogout).Methods("GET", "POST")

	// Application routes behind authentication
	appRoutes := router.NewRoute().Subrouter()
	appRoutes.Use(app.auth.AuthMiddleware)

	appRoutes.HandleFunc("/profile", app.handleUserProfile).Methods("GET")
	appRoutes.HandleFunc("/running-status", app.handleRunningStatus).Methods("GET")
	appRoutes.HandleFunc("/", app.handleIndex).Methods("GET")
	appRoutes.HandleFunc("/month/{month:[0-9]{4}-[0-9]{2}}", app.handleMonthView).Methods("GET")
	appRoutes.HandleFunc("/month/{month:[0-9]{4}-[0-9]{2}}.json", app.handleMonthExport).Methods("GET")

	dayPrefix := "/{date:[0-9]{4}-[0-9]{2}-[0-9]{2}}"
	appRoutes.HandleFunc(dayPrefix, app.handleDateView).Methods("GET")
	appRoutes.HandleFunc(dayPrefix+".json", app.handleDateExport).Methods("GET")
	appRoutes.HandleFunc(dayPrefix+"/add", app.handleAddEntry).Methods("POST")
	appRoutes.HandleFunc(dayPrefix+"/start-stop/{id}", app.handleStartStop).Methods("POST")
	appRoutes.HandleFunc(dayPrefix+"/update-timer/{id}", app.handleUpdateTimer).Methods("GET")
	appRoutes.HandleFunc(dayPrefix+"/edit-time/{id}", app.handleEditTime).Methods("POST")
	appRoutes.HandleFunc(dayPrefix+"/edit-description/{id}", app.handleEditDescription).Methods("POST")
	appRoutes.HandleFunc(dayPrefix+"/toggle-billable/{id}", app.handleToggleBillable).Methods("POST")
	appRoutes.HandleFunc(dayPrefix+"/delete/{id}", app.handleDeleteEntry).Methods("DELETE")

	return router, nil
}

func main() {
	err := godotenv.Load()
	if err != nil {
		log.Printf("Warning: .env file not found, using environment variables: %v", err)
	}

	app := NewApp()

	// Periodically remove expired sessions so the sessions table does not grow unbounded
	go func() {
		for {
			err := app.auth.CleanupExpiredSessions(context.Background())
			if err != nil {
				log.Printf("Error cleaning up expired sessions: %v", err)
			}

			time.Sleep(sessionCleanupInterval)
		}
	}()

	router, err := newRouter(app)
	if err != nil {
		log.Fatal(err)
	}

	log.Printf("Server starting on :%s with OIDC authentication...", app.config.Port)
	log.Printf("Redirect URL: %s", app.config.OIDC.RedirectURL)

	var server http.Server

	server.Addr = ":" + app.config.Port
	server.Handler = router
	server.ReadHeaderTimeout = readHeaderTimeout

	log.Fatal(server.ListenAndServe())
}
