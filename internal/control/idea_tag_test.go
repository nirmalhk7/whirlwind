package control

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/store"
)

func TestIdeaTagLookup(t *testing.T) {
	ctx := t.Context()
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	d := SupervisorDispatcher{DB: s.DB}
	seed := func(id, idea string) {
		t.Helper()
		_, err := s.DB.Exec("INSERT INTO resources VALUES('execution_plans',?,1,json_object('id',?,'idea_id',?,'stage','coding','plan_version',1),'')", id, id, idea)
		if err != nil {
			t.Fatal(err)
		}
	}
	seed("plan_one", "idea_1e2feb89414c343c")
	response, err := d.Handle(ctx, Request{Operation: TaskRecoveryOperation, PlanID: "0CB844D7"})
	data, _ := json.Marshal(response.Result)
	if err != nil || !strings.Contains(string(data), `"idea_crc32":"0cb844d7"`) {
		t.Errorf("lookup %s %v", data, err)
	}
	if err := s.Put(ctx, "checkpoints", "cp", map[string]string{"plan_id": "plan_one"}, 0); err != nil {
		t.Fatal(err)
	}
	cp, err := s.Get(ctx, "checkpoints", "cp")
	if err != nil || !strings.Contains(string(cp.Data), "0cb844d7") {
		t.Errorf("checkpoint %s %v", cp.Data, err)
	}
	seed("plan_two", "idea_670009b22c087272")
	seed("plan_three", "idea_a02552f76dbdf5fd")
	_, err = d.Handle(ctx, Request{Operation: TaskRecoveryOperation, PlanID: "19e33876"})
	if err == nil || !strings.Contains(err.Error(), "ambiguous idea CRC32 19e33876") || strings.Contains(err.Error(), "plan_two") || strings.Contains(err.Error(), "plan_three") {
		t.Errorf("collision %v", err)
	}
}
