// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"log/slog"
	"os"
	"strings"
)

// Logging. stdout is reserved for the output of a command (the JSON envelope or
// the summary for a person), so all log lines go to stderr: as JSON for machines,
// as text for people.
const (
	LogFormatJSON    = "json"
	LogFormatConsole = "console"

	LogLevelDebug = "debug"
	LogLevelInfo  = "info"
	LogLevelWarn  = "warn"
	LogLevelError = "error"

	// ServiceName is the value of the service field.
	ServiceName = "askur-find"

	logFieldService    = "service"
	logFieldInstanceID = "instance_id"
)

// NewLogger builds the slog logger. Writes to stderr so stdout stays clean for
// command output.
func NewLogger(format, level, instanceID string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: parseLogLevel(level)}
	var handler slog.Handler
	if strings.EqualFold(format, LogFormatConsole) {
		handler = slog.NewTextHandler(os.Stderr, opts)
	} else {
		handler = slog.NewJSONHandler(os.Stderr, opts)
	}
	return slog.New(handler).With(logFieldService, ServiceName, logFieldInstanceID, instanceID)
}

func parseLogLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case LogLevelDebug:
		return slog.LevelDebug
	case LogLevelWarn:
		return slog.LevelWarn
	case LogLevelError:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
