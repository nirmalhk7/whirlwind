package control

import (
	"encoding/json"
	"log"
	"strings"
	"time"

	"whirlwind/internal/store"
)

// TraceCommand records the outcome of a local command without recording its payload.
func TraceCommand(logger *log.Logger, request Request) func(error) {
	start := time.Now()
	poll := request.Operation == "provider.status" || strings.HasPrefix(request.Operation, "inspect.")
	if !poll {
		LogCommandEvent(logger, "started", request, nil)
	}
	return func(err error) {
		if err != nil {
			LogCommandEvent(logger, "failed after "+time.Since(start).Round(time.Millisecond).String(), request, err)
		} else if !poll {
			LogCommandEvent(logger, "succeeded after "+time.Since(start).Round(time.Millisecond).String(), request, nil)
		}
	}
}

func LogCommandEvent(logger *log.Logger, event string, request Request, err error) {
	if logger == nil {
		return
	}
	action := ""
	if request.Operation == "plan.review" {
		var payload struct{ Action string }
		if json.Unmarshal(request.Payload, &payload) == nil {
			switch payload.Action {
			case "approve", "revise", "reject":
				action = payload.Action
			}
		}
	}
	detail := ""
	if err != nil {
		detail = store.RedactText(err.Error())
	}
	if request.IdeaCRC32 != "" {
		event += " idea_crc32=" + request.IdeaCRC32
	}
	logger.Printf("command %s operation=%q request=%q project=%q plan=%q resource=%q version=%d action=%q error=%q",
		event, request.Operation, request.RequestID, request.ProjectID, request.PlanID, request.ResourceID, request.ExpectedVersion, action, detail)
}
