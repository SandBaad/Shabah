package xray

import (
	"bytes"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/logger"
)

func NewLogWriter() *LogWriter {
	return &LogWriter{}
}

type LogWriter struct {
	mu       sync.Mutex
	lastLine string
	quiet    bool   // the core tells more than the admin asked for
	observe  bool   // already-verbose stdout also contains the marker
	rest     []byte // unfinished line
}

// OnStranger is told about every connection to a REALITY inbound that had no
// valid key: the address, and why it was turned away.
var OnStranger func(addr, reason string, at int64, precise bool)

// Marker timestamps on stdout use the local clock of the child. Never
// label receipt times, old lines or coarse clocks as millisecond evidence.
func markerTime(line []byte, now time.Time) (int64, bool) {
	if len(line) >= 23 && line[19] == '.' {
		t, err := time.ParseInLocation("2006/01/02 15:04:05.000", string(line[:23]), time.Local)
		if err == nil && !t.After(now.Add(2*time.Second)) && !t.Before(now.Add(-30*time.Second)) {
			return t.UnixMilli(), true
		}
	}
	return now.UnixMilli(), false
}

const strangerMark = "REALITY: processed invalid connection from "

// sift keeps the lines the admin asked for. The others never leave this
// function; only strangers at the door are passed on, without their line.
func (lw *LogWriter) sift(m []byte) []byte {
	lw.rest = append(lw.rest, m...)
	end := bytes.LastIndexByte(lw.rest, '\n')
	if end < 0 && len(lw.rest) < 64<<10 {
		return nil
	}
	if end < 0 {
		end = len(lw.rest) - 1
	}
	out := []byte{}
	for line := range bytes.Lines(lw.rest[:end+1]) {
		if i := bytes.Index(line, []byte(strangerMark)); i >= 0 && OnStranger != nil {
			if addr, reason, ok := strings.Cut(strings.TrimSpace(string(line[i+len(strangerMark):])), ": "); ok {
				at, precise := markerTime(line, time.Now())
				OnStranger(addr, reason, at, precise)
			}
		}
		if lw.quiet && !bytes.Contains(line[:min(len(line), 40)], []byte("[Info]")) {
			out = append(out, line...)
		}
	}
	lw.rest = append([]byte{}, lw.rest[end+1:]...)
	return out
}

// LastLine is the last message worth showing when the core ends.
func (lw *LogWriter) LastLine() string {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return lw.lastLine
}

func (lw *LogWriter) Write(m []byte) (n int, err error) {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	size := len(m)
	if lw.observe && !lw.quiet {
		lw.sift(m)
	}
	if lw.quiet {
		if m = lw.sift(m); len(m) == 0 {
			return size, nil
		}
	}
	crashRegex := regexp.MustCompile(`(?i)(panic|exception|stack trace|fatal error)`)

	// Convert the data to a string
	message := strings.TrimSpace(string(m))

	// Check if the message contains a crash
	if crashRegex.MatchString(message) {
		logger.Debug("Core crash detected:\n", message)
		lw.lastLine = message
		err1 := writeCrashReport(m)
		if err1 != nil {
			logger.Error("Unable to write crash report:", err1)
		}
		return size, nil
	}

	regex := regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}\.\d{6}) \[([^\]]+)\] (.+)$`)
	messages := strings.SplitSeq(message, "\n")

	for msg := range messages {
		matches := regex.FindStringSubmatch(msg)

		if len(matches) > 3 {
			level := matches[2]
			msgBody := matches[3]
			msgBodyLower := strings.ToLower(msgBody)

			if strings.Contains(msgBodyLower, "tls handshake error") ||
				strings.Contains(msgBodyLower, "connection ends") {
				logger.Debug("XRAY: " + msgBody)
				lw.lastLine = ""
				continue
			}

			if strings.Contains(msgBodyLower, "failed") {
				logger.Error("XRAY: " + msgBody)
			} else {
				switch level {
				case "Debug":
					logger.Debug("XRAY: " + msgBody)
				case "Info":
					logger.Info("XRAY: " + msgBody)
				case "Warning":
					logger.Warning("XRAY: " + msgBody)
				case "Error":
					logger.Error("XRAY: " + msgBody)
				default:
					logger.Debug("XRAY: " + msg)
				}
			}
			lw.lastLine = ""
		} else if msg != "" {
			msgLower := strings.ToLower(msg)

			if strings.Contains(msgLower, "tls handshake error") ||
				strings.Contains(msgLower, "connection ends") {
				logger.Debug("XRAY: " + msg)
				lw.lastLine = msg
				continue
			}

			if strings.Contains(msgLower, "failed") {
				logger.Error("XRAY: " + msg)
			} else {
				logger.Debug("XRAY: " + msg)
			}
			lw.lastLine = msg
		}
	}

	return size, nil
}
