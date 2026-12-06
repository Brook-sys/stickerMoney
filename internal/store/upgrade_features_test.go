package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestUpgradePreservesExistingQueueAndNewFraming(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "previous.db")
	old, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{schemaV1, schemaV2, brandingSchema, `PRAGMA user_version=3;
	 INSERT INTO users(id,bot,chat) VALUES(1,'bot','chat');
	 INSERT INTO credit_events(operation,user_id,credit,kind,delta,at) VALUES('initial:1',1,'free','grant',2,1);
	 INSERT INTO inbound VALUES(1,'old',1);
	 INSERT INTO jobs(id,user_id,message_id,input_ref,state,credit,created_at,updated_at) VALUES(1,1,'old','locator','queued','free',1,1);
	 INSERT INTO credit_events(operation,user_id,credit,kind,delta,at,job_id) VALUES('reserve:1',1,'free','reserve',-1,1,1);`} {
		if _, err := old.ExecContext(ctx, script); err != nil {
			old.Close()
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	prior, err := db.ActiveJob(ctx, "bot", "chat")
	if err != nil || prior.FillSquare || prior.InputRef != "locator" {
		db.Close()
		t.Fatalf("old job: %+v %v", prior, err)
	}
	obs := InboundObservation{Bot: "bot", Chat: "chat", MessageID: "new"}
	if fresh, err := db.TrackInbound(ctx, obs); err != nil || !fresh {
		db.Close()
		t.Fatalf("new inbound %v %v", fresh, err)
	}
	if fresh, err := db.TrackInbound(ctx, obs); err != nil || fresh {
		db.Close()
		t.Fatalf("duplicate inbound %v %v", fresh, err)
	}
	job, dup, err := db.Admit(ctx, Admission{Bot: obs.Bot, Chat: obs.Chat, MessageID: obs.MessageID, InputRef: "new-locator", FillSquare: true})
	if err != nil || dup || !job.FillSquare || job.State != JobQueued {
		db.Close()
		t.Fatalf("new job: %+v %v %v", job, dup, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	j, err := db.GetJob(ctx, job.ID)
	if err != nil || !j.FillSquare {
		t.Fatalf("reopened job: %+v %v", j, err)
	}
	b, err := db.Balance(ctx, "bot", "chat")
	if err != nil || b.Free != 0 || b.Paid != 0 {
		t.Fatalf("balance %+v %v", b, err)
	}
}
