package testutil

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/edgecomet/engine/internal/common/configtypes"
)

// EventLogTemplate is the line each gateway writes per request, tab separated.
const EventLogTemplate = "{request_id}\t{event_type}\t{page_size}"

const (
	eventLogFileName      = "events.log"
	eventLogFieldSep      = "\t"
	eventLogFieldQuote    = `"`
	eventLogFieldCount    = 3
	eventLogRequestField  = 0
	eventLogPageSizeField = 2
	pageSizeBase          = 10
	pageSizeBitSize       = 64
)

// EventLogPath is the event log of the gateway whose config lives in egDir.
func EventLogPath(egDir string) string {
	return filepath.Join(egDir, eventLogFileName)
}

func eventLoggingIn(egDir string) *configtypes.EventLoggingConfig {
	return &configtypes.EventLoggingConfig{
		File: configtypes.EventFileConfig{
			Enabled:  true,
			Path:     EventLogPath(egDir),
			Template: EventLogTemplate,
		},
	}
}

// FindPageSize returns page_size of the event logged for requestID.
func FindPageSize(logPath, requestID string) (pageSize int64, found bool, err error) {
	data, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("failed to read event log %s: %w", logPath, err)
	}

	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, eventLogFieldSep)
		if len(fields) != eventLogFieldCount || unquoteField(fields[eventLogRequestField]) != requestID {
			continue
		}
		pageSize, err := strconv.ParseInt(unquoteField(fields[eventLogPageSizeField]), pageSizeBase, pageSizeBitSize)
		if err != nil {
			return 0, false, fmt.Errorf("invalid page_size %q: %w", fields[eventLogPageSizeField], err)
		}
		return pageSize, true, nil
	}
	return 0, false, nil
}

// unquoteField strips the quotes the file emitter puts around string values.
func unquoteField(field string) string {
	return strings.TrimSuffix(strings.TrimPrefix(field, eventLogFieldQuote), eventLogFieldQuote)
}
