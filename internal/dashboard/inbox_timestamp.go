package dashboard

import "time"

func firstInboxTime(values ...string) time.Time {
	for _, value := range values {
		if timestamp, err := time.Parse(time.RFC3339Nano, value); err == nil {
			return timestamp
		}
	}
	return time.Time{}
}

func inboxTimestamp(timestamp time.Time) string {
	if timestamp.IsZero() {
		return "time unknown"
	}
	return timestamp.Local().Format("2006-01-02 15:04")
}

func (d *Dashboard) recordInboxTime(kind, id string) time.Time {
	for _, record := range d.snapshot[kind] {
		if record.ID == id {
			return firstInboxTime(record.UpdatedAt)
		}
	}
	return time.Time{}
}
