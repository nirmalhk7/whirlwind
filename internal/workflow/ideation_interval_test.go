package workflow

import (
	"encoding/json"
	"testing"
)

func TestIdeationRequiresCronForScheduling(t *testing.T) {
	for _, raw := range []string{
		`{"interval_minutes":60,"timezone":"America/Denver"}`,
		`{"interval_minutes":15,"interval_timezone":"UTC"}`,
		`{"interval_minutes":15,"cron":"*/15 * * * *"}`,
	} {
		var schedule IdeationSchedule
		if err := json.Unmarshal([]byte(raw), &schedule); err == nil && schedule.Validate() == nil {
			t.Errorf("accepted unsupported interval schedule %s", raw)
		}
	}
}
