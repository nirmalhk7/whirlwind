package control

import (
	"encoding/json"
	"testing"

	"whirlwind/internal/model"
)

func TestInspectionRecordSizeMatchesWireEncoding(t *testing.T) {
	for _, data := range []json.RawMessage{nil, []byte(`{ "escaped": "<雪>&" }`), []byte(`{"invalid":}`)} {
		record := model.Record{ID: "row\n<", Version: 7, Data: data}
		encoded, marshalErr := json.Marshal(record)
		size, err := inspectionRecordSize(record)
		if marshalErr != nil {
			if err == nil || err.Error() != marshalErr.Error() || size != len(encoded)+1 {
				t.Fatalf("size error %v, want %v", err, marshalErr)
			}
			continue
		}
		if err != nil || size != len(encoded)+1 {
			t.Fatalf("size = %d, %v, want %d", size, err, len(encoded)+1)
		}
	}
}
