package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"whirlwind/internal/store"
)

var terminalLogHeader = regexp.MustCompile("^(" +
	"\\d{4}-\\d\\d-\\d\\dT\\S+) (run=\\S+(?: seq=\\d+)?) (stype=[\\w./-]+)(?: (.*))?$")

var logFieldToken = regexp.MustCompile("^[\\w./-]+$")

func terminalLogColor() bool {
	force := os.Getenv("FORCE_COLOR")
	return os.Getenv("NO_COLOR") == "" && force != "0" && (force != "" || os.Getenv("TERM") != "dumb")
}

// tail can split a stored record across writes. Buffer its unfinished line
// so styling never splits the metadata or an encoded message.
type terminalLogWriter struct {
	out     io.Writer
	pending bytes.Buffer
	color   bool
}

func (w *terminalLogWriter) Write(chunk []byte) (int, error) {
	size := len(chunk)
	for {
		line, rest, ok := bytes.Cut(chunk, []byte{'\n'})
		_, _ = w.pending.Write(line)
		if !ok {
			return size, nil
		}
		if err := w.flush(); err != nil {
			return size - len(rest), err
		}
		chunk = rest
	}
}

func (w *terminalLogWriter) flush() error {
	if w.pending.Len() == 0 {
		return nil
	}
	line := strings.TrimSuffix(w.pending.String(), "\r")
	w.pending.Reset()
	line = terminalLogText(line)
	match := terminalLogHeader.FindStringSubmatch(line)
	if match == nil {
		_, err := fmt.Fprintf(w.out, "message=%s\n", strconv.Quote(line))
		return err
	}
	timestamp := w.paint(90, "time="+strconv.Quote(match[1]))
	kind := w.paint(36, match[3])
	payload := w.logPayload(match[3], match[4])
	if payload != "" {
		payload = " " + payload
	}
	_, err := fmt.Fprintf(w.out, "%s %s %s%s\n", timestamp, match[2], kind, payload)
	return err
}

func (w *terminalLogWriter) logPayload(kind, payload string) string {
	payload, truncated := strings.CutPrefix(payload, "truncated=true ")
	data, structured := strings.CutPrefix(payload, "data=")
	if kind == "stype=run/details" {
		var ok bool
		if payload, ok = store.PublicRunLogDetailsSummary(payload); !ok {
			payload = "message=\"Run details unavailable\""
		}
		status, rest, _ := strings.Cut(payload, " ")
		if value, ok := strings.CutPrefix(status, "status="); ok && logFieldToken.MatchString(value) {
			payload = w.paint(runStatusColor(value), status)
			if rest != "" {
				payload += " " + rest
			}
		}
	} else if structured {
		payload = ""
		if kind == "stype=session/update" {
			payload = terminalToolUpdate(data)
		}
		if payload == "" {
			payload = "data=" + strconv.Quote(data)
		}
	} else if truncated && kind == "stype=session/update" && strings.HasPrefix(payload, "message=") {
		payload = "message=\"Session update payload omitted\""
	}
	if truncated {
		return "truncated=true " + payload
	}
	return payload
}

func runStatusColor(status string) int {
	switch status {
	case "failed", "error":
		return 31
	case "cancelled", "canceled", "blocked":
		return 33
	case "complete", "completed", "succeeded":
		return 32
	default:
		return 36
	}
}

// ACP tool frames can carry file contents in rawOutput or provider metadata.
// Display only the fields needed to follow the tool's progress.
func terminalToolUpdate(data string) string {
	var frame struct {
		Params struct {
			Update struct {
				Kind   string `json:"sessionUpdate"`
				ID     string `json:"toolCallId"`
				Status string `json:"status"`
			} `json:"update"`
		} `json:"params"`
	}
	if json.Unmarshal([]byte(data), &frame) != nil {
		return ""
	}
	update := frame.Params.Update
	if update.Kind != "tool_call" && update.Kind != "tool_call_update" {
		return ""
	}
	fields := []string{"update=" + update.Kind}
	for _, field := range []struct{ key, value string }{
		{"tool_call_id", update.ID},
		{"status", update.Status},
	} {
		if field.value == "" {
			continue
		}
		fields = append(fields, logField(field.key, field.value))
	}
	return strings.Join(fields, " ")
}

func logField(key, value string) string {
	value = terminalLogText(value)
	if !logFieldToken.MatchString(value) {
		value = strconv.Quote(value)
	}
	return key + "=" + value
}

func (w *terminalLogWriter) paint(color int, value string) string {
	if !w.color {
		return value
	}
	return fmt.Sprintf("\x1b[%dm%s\x1b[0m", color, value)
}

func terminalLogText(line string) string {
	var safe strings.Builder
	for _, ch := range line {
		if unicode.IsControl(ch) && ch != '\t' {
			_, _ = fmt.Fprintf(&safe, "\\u%04x", ch)
		} else {
			safe.WriteRune(ch)
		}
	}
	return safe.String()
}
