package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// sanitizeLogValue strips newlines from untrusted values before logging to
// prevent log injection.
func sanitizeLogValue(value string) string {
	value = strings.ReplaceAll(value, "\n", "\\n")

	return strings.ReplaceAll(value, "\r", "\\r")
}

// handleLogin initiates the OIDC login flow.
func (a *App) handleLogin(writer http.ResponseWriter, req *http.Request) {
	state, err := a.auth.GenerateState()
	if err != nil {
		log.Printf("Error generating state: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}

	http.SetCookie(writer, a.flowCookie("oauth_state", state, oauthCookieMaxAge))

	// PKCE verifier is needed again in the callback, so keep it in a cookie
	verifier := a.auth.GenerateVerifier()
	http.SetCookie(writer, a.flowCookie("oauth_verifier", verifier, oauthCookieMaxAge))

	authURL := a.auth.GetAuthURL(state, verifier)
	http.Redirect(writer, req, authURL, http.StatusFound)
}

// flowCookie builds a short-lived cookie used during the OAuth flow.
// A negative maxAge clears the cookie.
func (a *App) flowCookie(name, value string, maxAge int) *http.Cookie {
	//nolint:gosec // G124: Secure is set from the redirect URL scheme; forcing it would break plain-HTTP setups.
	return &http.Cookie{
		Name:        name,
		Value:       value,
		Quoted:      false,
		Path:        "/",
		Domain:      "",
		Expires:     time.Time{},
		RawExpires:  "",
		MaxAge:      maxAge,
		Secure:      a.auth.SecureCookies(),
		HttpOnly:    true,
		SameSite:    http.SameSiteLaxMode,
		Partitioned: false,
		Raw:         "",
		Unparsed:    nil,
	}
}

// verifyCallbackState checks the state parameter against the state cookie and
// clears the cookie. It reports whether the callback may proceed.
func (a *App) verifyCallbackState(writer http.ResponseWriter, req *http.Request) bool {
	stateCookie, err := req.Cookie("oauth_state")
	if err != nil {
		log.Printf("No state cookie found: %v", err)
		http.Error(writer, "Invalid state", http.StatusBadRequest)

		return false
	}

	state := req.URL.Query().Get("state")
	if state == "" || state != stateCookie.Value {
		//nolint:gosec // G706: the untrusted value is passed through sanitizeLogValue.
		log.Printf("State mismatch: expected %s, got %s", stateCookie.Value, sanitizeLogValue(state))
		http.Error(writer, "Invalid state parameter", http.StatusBadRequest)

		return false
	}

	http.SetCookie(writer, a.flowCookie("oauth_state", "", -1))

	return true
}

// popPKCEVerifier reads the PKCE verifier cookie and clears it.
func (a *App) popPKCEVerifier(writer http.ResponseWriter, req *http.Request) (string, bool) {
	verifierCookie, err := req.Cookie("oauth_verifier")
	if err != nil {
		log.Printf("No PKCE verifier cookie found: %v", err)
		http.Error(writer, "Invalid PKCE verifier", http.StatusBadRequest)

		return "", false
	}

	http.SetCookie(writer, a.flowCookie("oauth_verifier", "", -1))

	return verifierCookie.Value, true
}

// callbackReturnURL determines where to send the user after login and clears
// the return_url cookie. Only local paths are accepted to prevent open
// redirects.
func (a *App) callbackReturnURL(writer http.ResponseWriter, req *http.Request) string {
	returnCookie, err := req.Cookie("return_url")
	if err != nil {
		return "/"
	}

	http.SetCookie(writer, a.flowCookie("return_url", "", -1))

	decodedURL, err := url.QueryUnescape(returnCookie.Value)
	if err != nil || !strings.HasPrefix(decodedURL, "/") || strings.HasPrefix(decodedURL, "//") {
		return "/"
	}

	return decodedURL
}

// handleCallback handles the OIDC callback.
func (a *App) handleCallback(writer http.ResponseWriter, req *http.Request) {
	if !a.verifyCallbackState(writer, req) {
		return
	}

	verifier, ok := a.popPKCEVerifier(writer, req)
	if !ok {
		return
	}

	if errMsg := req.URL.Query().Get("error"); errMsg != "" {
		//nolint:gosec // G706: the untrusted values are passed through sanitizeLogValue.
		log.Printf("OIDC error: %s - %s",
			sanitizeLogValue(errMsg), sanitizeLogValue(req.URL.Query().Get("error_description")))
		http.Error(writer, "Authentication failed", http.StatusBadRequest)

		return
	}

	code := req.URL.Query().Get("code")
	if code == "" {
		log.Printf("No authorization code received")
		http.Error(writer, "No authorization code received", http.StatusBadRequest)

		return
	}

	user, err := a.auth.ExchangeCode(req.Context(), code, verifier)
	if err != nil {
		log.Printf("Error exchanging code: %v", err)
		http.Error(writer, "Authentication failed", http.StatusInternalServerError)

		return
	}

	session, err := a.auth.CreateSession(req.Context(), user.ID)
	if err != nil {
		log.Printf("Error creating session: %v", err)
		http.Error(writer, "Failed to create session", http.StatusInternalServerError)

		return
	}

	http.SetCookie(writer,
		a.flowCookie("session", session.ID, int(session.ExpiresAt.Sub(session.CreatedAt).Seconds())))

	returnURL := a.callbackReturnURL(writer, req)

	log.Printf("User %s (%s) logged in successfully", sanitizeLogValue(user.Name), sanitizeLogValue(user.Email))
	//nolint:gosec // G710: callbackReturnURL only returns validated local paths.
	http.Redirect(writer, req, returnURL, http.StatusFound)
}

// handleLogout logs out the user.
func (a *App) handleLogout(writer http.ResponseWriter, req *http.Request) {
	sessionCookie, err := req.Cookie("session")
	if err == nil {
		err := a.auth.DeleteSession(req.Context(), sessionCookie.Value)
		if err != nil {
			log.Printf("Error deleting session: %v", err)
		}
	}

	http.SetCookie(writer, a.flowCookie("session", "", -1))
	http.Redirect(writer, req, "/login", http.StatusFound)
}

// handleLoginPage serves the login page.
func (a *App) handleLoginPage(writer http.ResponseWriter, req *http.Request) {
	// Already logged in? Go straight to the app.
	sessionCookie, err := req.Cookie("session")
	if err == nil {
		user, err := a.auth.GetUserFromSession(req.Context(), sessionCookie.Value)
		if err == nil && user != nil {
			http.Redirect(writer, req, "/", http.StatusFound)

			return
		}
	}

	tmplData := struct {
		Title string
	}{
		Title: "Login - Punchcard",
	}

	err = a.templates.ExecuteTemplate(writer, "login.html", tmplData)
	if err != nil {
		log.Printf("Error rendering login template: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}
}

// handleUserProfile shows user profile information.
func (a *App) handleUserProfile(writer http.ResponseWriter, req *http.Request) {
	user := GetUserFromContext(req)
	if user == nil {
		http.Error(writer, "User not found", http.StatusUnauthorized)

		return
	}

	tmplData := struct {
		Title string
		User  *User
		Stats *UserStats
	}{
		Title: "Profile - Punchcard",
		User:  user,
		Stats: a.getUserStats(req.Context(), user.ID),
	}

	err := a.templates.ExecuteTemplate(writer, "profile.html", tmplData)
	if err != nil {
		log.Printf("Error rendering profile template: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}
}

// UserStats holds user statistics.
type UserStats struct {
	TotalEntries        int     `json:"total_entries"`
	TotalHoursThisWeek  float64 `json:"total_hours_this_week"`
	TotalHoursThisMonth float64 `json:"total_hours_this_month"`
	TotalHoursAllTime   float64 `json:"total_hours_all_time"`
}

// getUserStats calculates statistics for a user.
func (a *App) getUserStats(ctx context.Context, userID int) *UserStats {
	stats := UserStats{
		TotalEntries:        0,
		TotalHoursThisWeek:  0,
		TotalHoursThisMonth: 0,
		TotalHoursAllTime:   0,
	}

	err := a.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM time_entries WHERE user_id = ?
	`, userID).Scan(&stats.TotalEntries)
	if err != nil {
		log.Printf("Error getting total entries: %v", err)
	}

	// Week starts on Monday, matching getWeekStats.
	now := todayStart()

	weekday := int(now.Weekday())
	if weekday == 0 { // Sunday
		weekday = 7
	}

	weekStart := now.AddDate(0, 0, -(weekday - 1))
	weekEnd := weekStart.AddDate(0, 0, daysPerWeek)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	monthEnd := monthStart.AddDate(0, 1, 0)

	stats.TotalHoursThisWeek = a.sumBillableHours(ctx, userID, &weekStart, &weekEnd)
	stats.TotalHoursThisMonth = a.sumBillableHours(ctx, userID, &monthStart, &monthEnd)
	stats.TotalHoursAllTime = a.sumBillableHours(ctx, userID, nil, nil)

	return &stats
}

// sumBillableHours sums the billable hours of a user's entries. When from and
// to are non-nil, only entries with a date in [from, to) are counted.
func (a *App) sumBillableHours(ctx context.Context, userID int, fromDate, toDate *time.Time) float64 {
	query := `
		SELECT start_time, end_time, is_running, billable
		FROM time_entries
		WHERE user_id = ?`
	args := []any{userID}

	if fromDate != nil && toDate != nil {
		query += " AND date >= ? AND date < ?"

		args = append(args, fromDate.Format(dateFormat), toDate.Format(dateFormat))
	}

	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		log.Printf("Error querying billable hours: %v", err)

		return 0
	}
	defer func() {
		closeErr := rows.Close()
		if closeErr != nil {
			log.Printf("Error closing rows: %v", closeErr)
		}
	}()

	var total float64

	for rows.Next() {
		total += billableRowHours(rows)
	}

	rowsErr := rows.Err()
	if rowsErr != nil {
		log.Printf("Error iterating billable hours: %v", rowsErr)
	}

	return total
}

// billableRowHours scans one row of billable-hours data and returns its
// duration in hours; non-billable or unreadable rows count as zero.
func billableRowHours(rows *sql.Rows) float64 {
	var (
		startTime, endTime  sql.NullInt64
		isRunning, billable bool
	)

	err := rows.Scan(&startTime, &endTime, &isRunning, &billable)
	if err != nil {
		log.Printf("Error scanning entry: %v", err)

		return 0
	}

	if !billable {
		return 0
	}

	entry := TimeEntry{
		ID:          0,
		Description: "",
		Date:        time.Time{},
		StartTime:   time.Time{},
		EndTime:     time.Time{},
		IsRunning:   isRunning,
		Billable:    billable,
	}
	if startTime.Valid {
		entry.StartTime = time.Unix(startTime.Int64, 0)
	}

	if endTime.Valid {
		entry.EndTime = time.Unix(endTime.Int64, 0)
	}

	return entry.Duration().Hours()
}
