package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
)

// loadClient parses common flags and builds an API client from the config.
func loadClient(jsonOut bool) (*client, error) {
	config, err := loadConfig()
	if err != nil {
		return nil, err
	}

	return newClient(config, jsonOut), nil
}

// cmdStart starts a timer for a new entry.
func cmdStart(args []string, stdout io.Writer) error {
	var (
		jsonOut bool
		date    string
	)

	flags := newFlagSet("start", stdout, &jsonOut)
	flags.StringVar(&date, "date", "", "entry date as YYYY-MM-DD (default: today)")

	description, err := parseWithPositional(flags, args)
	if err != nil {
		return err
	}

	if description == "" {
		return errDescriptionRequired
	}

	apiClient, err := loadClient(jsonOut)
	if err != nil {
		return err
	}

	body, err := json.Marshal(map[string]string{"description": description, "date": date})
	if err != nil {
		return fmt.Errorf("failed to encode request: %w", err)
	}

	var response startResponse

	err = apiClient.call(stdout, http.MethodPost, "/timers/start", string(body), &response)
	if err != nil || jsonOut {
		return err
	}

	for _, stopped := range response.Stopped {
		printf(stdout, "Stopped: %s (%s)\n", stopped.Description, stopped.Duration)
	}

	printf(stdout, "Started timer: %s\n", response.Started.Description)

	return nil
}

// cmdStop stops the running timer.
func cmdStop(args []string, stdout io.Writer) error {
	var jsonOut bool

	flags := newFlagSet("stop", stdout, &jsonOut)

	err := flags.Parse(args)
	if err != nil {
		return fmt.Errorf("failed to parse flags: %w", err)
	}

	apiClient, err := loadClient(jsonOut)
	if err != nil {
		return err
	}

	var response stopResponse

	err = apiClient.call(stdout, http.MethodPost, "/timers/stop", "", &response)
	if err != nil || jsonOut {
		return err
	}

	if len(response.Stopped) == 0 {
		printLine(stdout, "No timer was running.")

		return nil
	}

	for _, stopped := range response.Stopped {
		printf(stdout, "Stopped: %s (%s)\n", stopped.Description, stopped.Duration)
	}

	return nil
}

// cmdStatus shows the running timer and today's totals.
func cmdStatus(args []string, stdout io.Writer) error {
	var jsonOut bool

	flags := newFlagSet("status", stdout, &jsonOut)

	err := flags.Parse(args)
	if err != nil {
		return fmt.Errorf("failed to parse flags: %w", err)
	}

	apiClient, err := loadClient(jsonOut)
	if err != nil {
		return err
	}

	var response statusResponse

	err = apiClient.call(stdout, http.MethodGet, "/status", "", &response)
	if err != nil || jsonOut {
		return err
	}

	if response.Running && response.RunningEntry != nil {
		printf(stdout, "Running: %s (%s)\n", response.RunningEntry.Description, response.RunningEntry.Duration)
	} else {
		printLine(stdout, "No timer running.")
	}

	printf(stdout, "Today (%s): %d entries, %.1fh billable\n",
		response.Date, response.TodayEntries, response.TodayHours)

	return nil
}

// cmdEntries lists entries in a date range (default: today).
func cmdEntries(args []string, stdout io.Writer) error {
	var (
		jsonOut          bool
		fromDate, toDate string
	)

	flags := newFlagSet("entries", stdout, &jsonOut)
	flags.StringVar(&fromDate, "from", "", "start date as YYYY-MM-DD (default: today)")
	flags.StringVar(&toDate, "to", "", "end date as YYYY-MM-DD, inclusive (default: today)")

	err := flags.Parse(args)
	if err != nil {
		return fmt.Errorf("failed to parse flags: %w", err)
	}

	apiClient, err := loadClient(jsonOut)
	if err != nil {
		return err
	}

	query := "?from=" + fromDate + "&to=" + toDate

	var response entriesResponse

	err = apiClient.call(stdout, http.MethodGet, "/entries"+query, "", &response)
	if err != nil || jsonOut {
		return err
	}

	if len(response.Entries) == 0 {
		printf(stdout, "No entries between %s and %s.\n", response.From, response.To)

		return nil
	}

	for _, item := range response.Entries {
		marker := " "
		if item.IsRunning {
			marker = "*"
		}

		billable := "billable"
		if !item.Billable {
			billable = "not billable"
		}

		printf(stdout, "%s %-5d %s  %-8s  %-13s  %s\n",
			marker, item.ID, item.Date, item.Duration, billable, item.Description)
	}

	return nil
}

// cmdEdit updates fields of an existing entry by ID.
func cmdEdit(args []string, stdout io.Writer) error {
	var (
		jsonOut     bool
		description string
		duration    string
		billable    string
		date        string
	)

	flags := newFlagSet("edit", stdout, &jsonOut)
	flags.StringVar(&description, "description", "", "new task description")
	flags.StringVar(&duration, "duration", "", "new duration, e.g. '1:30' or '1.5' (hours)")
	flags.StringVar(&billable, "billable", "", "set billable flag: true or false")
	flags.StringVar(&date, "date", "", "move the entry to this date (YYYY-MM-DD)")

	entryID, err := parseWithPositional(flags, args)
	if err != nil {
		return err
	}

	if entryID == "" {
		return errEntryIDRequired
	}

	body, err := editRequestBody(description, duration, billable, date)
	if err != nil {
		return err
	}

	apiClient, err := loadClient(jsonOut)
	if err != nil {
		return err
	}

	var response updateResponse

	err = apiClient.call(stdout, http.MethodPatch, "/entries/"+entryID, body, &response)
	if err != nil || jsonOut {
		return err
	}

	printf(stdout, "Updated #%d: %s (%s)\n",
		response.Updated.ID, response.Updated.Description, response.Updated.Duration)

	return nil
}

// editRequestBody builds the PATCH body from the provided flags.
func editRequestBody(description, duration, billable, date string) (string, error) {
	fields := map[string]any{}

	if description != "" {
		fields["description"] = description
	}

	if duration != "" {
		fields["duration"] = duration
	}

	if date != "" {
		fields["date"] = date
	}

	if billable != "" {
		if billable != "true" && billable != "false" {
			return "", errBillableInvalid
		}

		fields["billable"] = billable == "true"
	}

	if len(fields) == 0 {
		return "", errNoEditFields
	}

	body, err := json.Marshal(fields)
	if err != nil {
		return "", fmt.Errorf("failed to encode request: %w", err)
	}

	return string(body), nil
}

// cmdDelete removes an entry by ID.
func cmdDelete(args []string, stdout io.Writer) error {
	var jsonOut bool

	flags := newFlagSet("delete", stdout, &jsonOut)

	entryID, err := parseWithPositional(flags, args)
	if err != nil {
		return err
	}

	if entryID == "" {
		return errEntryIDRequired
	}

	apiClient, err := loadClient(jsonOut)
	if err != nil {
		return err
	}

	var response deleteResponse

	err = apiClient.call(stdout, http.MethodDelete, "/entries/"+entryID, "", &response)
	if err != nil || jsonOut {
		return err
	}

	printf(stdout, "Deleted #%d: %s (%s, %s)\n",
		response.Deleted.ID, response.Deleted.Description, response.Deleted.Date, response.Deleted.Duration)

	return nil
}

// cmdExport downloads a month as Kimai-compatible JSON.
func cmdExport(args []string, stdout io.Writer) error {
	var (
		jsonOut bool
		month   string
		outFile string
	)

	flags := newFlagSet("export", stdout, &jsonOut)
	flags.StringVar(&month, "month", "", "month to export as YYYY-MM (default: current month)")
	flags.StringVar(&outFile, "o", "", "write the export to this file instead of stdout")

	err := flags.Parse(args)
	if err != nil {
		return fmt.Errorf("failed to parse flags: %w", err)
	}

	apiClient, err := loadClient(jsonOut)
	if err != nil {
		return err
	}

	query := ""
	if month != "" {
		query = "?month=" + month
	}

	body, err := apiClient.request(http.MethodGet, "/export"+query, "")
	if err != nil {
		return err
	}

	if outFile != "" {
		err = os.WriteFile(outFile, body, exportFilePerm)
		if err != nil {
			return fmt.Errorf("failed to write %s: %w", outFile, err)
		}

		printf(stdout, "Wrote export to %s\n", outFile)

		return nil
	}

	_, err = stdout.Write(body)
	if err != nil {
		return fmt.Errorf("failed to write output: %w", err)
	}

	return nil
}
