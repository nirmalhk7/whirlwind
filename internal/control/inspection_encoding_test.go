package control

import (
	"database/sql"
	"reflect"
	"testing"
)

func TestInspectionContinuationPayloads(t *testing.T) {
	for _, encoding := range []string{"UTF-8", "UTF-16le", "UTF-16be"} {
		t.Run(encoding, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			// Unmigrated databases have no inspection index or JSON constraint.
			_, err = db.Exec("PRAGMA encoding = '" + encoding + "';" + `
				CREATE TABLE resources(kind TEXT, id TEXT, version INTEGER, data TEXT, updated_at TEXT);
				INSERT INTO resources VALUES ('reviews','first',1,'{}','same'),
					('reviews','second',2,'{"review":"α 🌱 < & >"}','same'),
					('reviews','third',3,'','same');`)
			if err != nil {
				t.Fatal(err)
			}
			d := SupervisorDispatcher{DB: db}
			page, err := d.readRecords(t.Context(), Request{ResourceID: "reviews", EventCursor: 1}, 0)
			if err != nil || len(page.Records) != 2 {
				t.Fatalf("continuation: %+v, %v", page, err)
			}
			if string(page.Records[0].Data) != `{"review":"α 🌱 < & >"}` || !reflect.DeepEqual([]byte(page.Records[1].Data), []byte{}) {
				t.Fatalf("changed payloads: %+v", page.Records)
			}
		})
	}
}
