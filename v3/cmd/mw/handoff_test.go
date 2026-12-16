package main

import (
	"crypto/rand"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestHandoffStandby(t *testing.T) {
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable PostgreSQL with createdb")
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name := "mw3_handoff_" + rand.Text()
	ident := pgx.Identifier{name}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec(ctx, "DROP DATABASE "+ident); err != nil {
			t.Error(err)
		}
	}()
	cfg := admin.Config()
	cfg.Database = name
	db, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	checkDrain(t, db)
	_, err = db.Exec(ctx, `CREATE SCHEMA mw_archive;
 CREATE TABLE mw_archive.adoptions(digest text primary key);
 INSERT INTO mw_archive.adoptions VALUES ('snapshot');
 CREATE TABLE mw3_work(project text,body jsonb,principal text,expires timestamptz,id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY);
 INSERT INTO mw3_work VALUES ('archive:snapshot','{"stage":"held"}');`)
	if err != nil {
		t.Fatal(err)
	}
	change := func(phase string) {
		t.Helper()
		if err := transferEvent(ctx, db, "source", "snapshot", phase, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	const add = `INSERT INTO mw3_work VALUES ('new','{"stage":"ready"}')`
	change("staged")
	if _, err = db.Exec(ctx, add); err == nil {
		t.Fatal("standby accepted work")
	}
	change("active")
	change("rollback")
	if _, err = db.Exec(ctx, add); err == nil {
		t.Fatal("rolled back database accepted work")
	}
	change("staged")
	change("active")
	if _, err = db.Exec(ctx, add); err != nil {
		t.Fatal(err)
	}
	if transferEvent(ctx, db, "source", "snapshot", "rollback", "", "") == nil {
		t.Fatal("lost new work on rollback")
	}
}

func checkDrain(t *testing.T, db *pgx.Conn) {
	ctx := t.Context()
	_, err := db.Exec(ctx, `CREATE TEMP TABLE work_items(document jsonb);
 CREATE TEMP TABLE delivery_leases(expires_at timestamptz);
 CREATE TEMP TABLE jobs(locked_until timestamptz);
 CREATE TEMP TABLE worker_checks(ended_at timestamptz);
 INSERT INTO worker_checks VALUES(NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	var identity string
	if err = db.QueryRow(ctx, `SELECT system_identifier::text||'/'||oid::text FROM pg_database,pg_control_system() WHERE datname=current_database()`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if r, e := readDrain(ctx, db); e != nil || r != (drainReport{Checks: 1}) {
		t.Fatalf("pending check report %+v %v", r, e)
	}
	if drained(ctx, db, identity) == nil {
		t.Fatal("pending verification was discarded")
	}

	if _, err = db.Exec(ctx, "UPDATE worker_checks SET ended_at=now()"); err != nil {
		t.Fatal(err)
	}
	if err = drained(ctx, db, identity); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, `INSERT INTO work_items VALUES('{"stage":"build","lease":{}}')`); err != nil {
		t.Fatal(err)
	}
	if drained(ctx, db, identity) == nil {
		t.Fatal("ignored active assignment")
	}
}
