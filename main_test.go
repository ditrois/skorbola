package main

import (
	"app/scores"
	"path/filepath"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
)

func TestScoreboardUsesStoredRowsOnly(t *testing.T) {
	c := laraveltest.New(t, options(), laraveltest.Env(map[string]string{
		"APP_ENV": "testing", "DATABASE_URL": "sqlite:" + filepath.Join(t.TempDir(), "web.sqlite"),
		"APP_URL": "http://localhost", "API_FOOTBALL_KEY": "", "OTEL_SDK_DISABLED": "true",
	}), laraveltest.RefreshDatabase)
	ctx := c.Context()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c.TravelTo(now)
	day := scores.Local(now).Format(time.DateOnly)
	c.Get("/").AssertOK().AssertSee("Data pertandingan belum tersedia")
	if _, err := db.Exec(ctx, "insert into score_days(day,fetched_at) values(?,?)", day, now.Unix()); err != nil {
		t.Fatal(err)
	}
	for index, status := range []string{"2H", "FT", "NS"} {
		if _, err := db.Exec(ctx, `insert into fixtures(id,day,league_id,kickoff,league,home,away,status,home_goals,away_goals,elapsed)
			values(?,?,?,?,?,?,?,?,?,?,?)`, index+1, day, 12, now.Unix(), "Liga Uji Indonesia", "Tuan Rumah "+status,
			"Tamu", status, 0, 2, 61); err != nil {
			t.Fatal(err)
		}
	}
	c.Get("/").AssertOK().AssertSee("Liga Uji Indonesia").AssertSee("Tuan Rumah FT")
	c.Get("/?status=live").AssertOK().AssertSee("Tuan Rumah 2H").AssertDontSee("Tuan Rumah FT")
	c.Get("/?status=selesai").AssertOK().AssertSee("Tuan Rumah FT").AssertDontSee("Tuan Rumah 2H")
	c.Get("/?tanggal=2026-19-15").AssertStatus(400)
	c.Get("/assets/skorbola.css").AssertOK()
	c.AssertDatabaseCount("api_requests", 0)
}
