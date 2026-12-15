package scores

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
)

func testDatabase(t *testing.T) context.Context {
	t.Helper()
	app := laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver}, Migrations: Migrations,
		Configure: func(cfg *config.Config, _ *config.Env) {
			cfg.Database.Init = []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"}
		},
	}, laraveltest.Env(map[string]string{
		"APP_ENV": "testing", "DATABASE_URL": "sqlite:" + filepath.Join(t.TempDir(), "scores.sqlite"),
		"APP_URL": "http://localhost", "OTEL_SDK_DISABLED": "true",
	}), laraveltest.RefreshDatabase)
	return app.Context()
}

func fixturePayload(id int64, kickoff time.Time, country, state string, score *int) providerFixture {
	var f providerFixture
	f.Fixture.ID, f.Fixture.Timestamp, f.Fixture.Status.Short = id, kickoff.Unix(), state
	f.League.ID, f.League.Country, f.League.Name = 12, country, "Original Test League"
	f.Teams.Home.Name, f.Teams.Away.Name = "Test Home", "Test Away"
	f.Goals.Home, f.Goals.Away = score, score
	return f
}

func testAPI(t *testing.T, now *time.Time, handler func(*http.Request) (int, any)) (*Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/fixtures" || r.Header.Get("x-apisports-key") != "synthetic-test-key" ||
			r.URL.Query().Get("timezone") != Timezone || len(r.URL.Query()) != 2 {
			t.Errorf("unexpected provider request %s", r.URL.RequestURI())
		}
		status, data := handler(r)
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(data); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	client := NewClient("synthetic-test-key")
	client.endpoint = server.URL + "/fixtures"
	client.now = func() time.Time { return *now }
	return client, &calls
}

func response(fixtures ...providerFixture) map[string]any {
	if fixtures == nil {
		fixtures = []providerFixture{}
	}
	return map[string]any{"response": fixtures, "errors": []any{}, "paging": map[string]int{"total": 1}}
}

func runSync(t *testing.T, ctx context.Context, client *Client) {
	t.Helper()
	if err := client.Sync(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCronBatchesIndonesianFixturesAndStopsAfterFullTime(t *testing.T) {
	ctx := testDatabase(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, zone)
	kickoff := now.Add(7 * time.Hour)
	day := now.Format(time.DateOnly)
	status := "NS"
	client, calls := testAPI(t, &now, func(r *http.Request) (int, any) {
		if r.URL.Query().Get("date") != day {
			return 200, response()
		}
		return 200, response(fixturePayload(1, kickoff, "Indonesia", status, nil), fixturePayload(2, kickoff, "Japan", status, nil))
	})
	for range 3 {
		runSync(t, ctx, client)
		now = now.Add(time.Minute)
	}
	data, err := ReadDay(ctx, day)
	if err != nil || data.LastFetched == 0 || len(data.Fixtures) != 1 || data.Fixtures[0].ID != 1 {
		t.Fatalf("unexpected stored scoreboard: %+v, %v", data, err)
	}

	now = kickoff.Add(-time.Minute)
	runSync(t, ctx, client)
	if calls.Load() != 3 {
		t.Fatal("cron called the API before kickoff")
	}
	now = kickoff
	status = "1H"
	runSync(t, ctx, client)
	now = now.Add(time.Minute)
	runSync(t, ctx, client)
	if calls.Load() != 4 {
		t.Fatal("cron called the API within the five-minute live interval")
	}
	now = kickoff.Add(110 * time.Minute)
	status = "FT"
	runSync(t, ctx, client)
	now = now.Add(12 * time.Minute)
	runSync(t, ctx, client)
	if calls.Load() != 5 {
		t.Fatal("cron kept polling after full time")
	}
	data, err = ReadDay(ctx, day)
	if err != nil || len(data.Fixtures) != 1 || data.Fixtures[0].Status != "FT" {
		t.Fatalf("final score did not persist: %+v, %v", data, err)
	}
}

func TestFailedProviderResponsePreservesStoredScoresAndBacksOff(t *testing.T) {
	ctx := testDatabase(t)
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, zone)
	day := now.Format(time.DateOnly)
	kickoff := now.Add(-time.Hour)
	goal := 0
	shouldFail := false
	client, calls := testAPI(t, &now, func(r *http.Request) (int, any) {
		if r.URL.Query().Get("date") != day {
			return 200, response()
		}
		if shouldFail {
			return 200, map[string]any{"errors": map[string]string{"plan": "unavailable"}, "response": []any{}}
		}
		return 200, response(fixturePayload(1, kickoff, "Indonesia", "2H", &goal))
	})
	for range 3 {
		runSync(t, ctx, client)
	}
	before, err := ReadDay(ctx, day)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	shouldFail = true
	if err := client.Sync(ctx); err == nil {
		t.Fatal("provider error treated as an authoritative empty scoreboard")
	}
	after, err := ReadDay(ctx, day)
	if err != nil || after.LastFetched != before.LastFetched || len(after.Fixtures) != 1 ||
		after.Fixtures[0].HomeGoals == nil || *after.Fixtures[0].HomeGoals != 0 {
		t.Fatalf("last good snapshot lost: %+v, %v", after, err)
	}
	now = now.Add(time.Minute)
	runSync(t, ctx, client)
	if calls.Load() != 4 {
		t.Fatal("provider was retried during backoff")
	}
}

func TestSharedBudgetCapsConcurrentCronAndSurvivesMidnight(t *testing.T) {
	ctx := testDatabase(t)
	now := time.Date(2026, 12, 15, 23, 59, 0, 0, zone)
	if _, err := db.Exec(ctx, `with recursive numbers(n) as (values(1) union all select n+1 from numbers where n<99)
		insert into api_requests(requested_at) select ? from numbers`, now.Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	client, calls := testAPI(t, &now, func(_ *http.Request) (int, any) { return 200, response() })

	var group sync.WaitGroup
	results := make(chan error, 12)
	for range cap(results) {
		group.Go(func() { results <- client.Sync(db.Concurrent(ctx)) })
	}
	group.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("wanted one reservation under concurrency, got %d", calls.Load())
	}

	now = now.Add(2 * time.Minute)
	runSync(t, ctx, client)
	if calls.Load() != 1 {
		t.Fatal("the budget reset at local midnight")
	}
	now = now.Add(24 * time.Hour)
	runSync(t, ctx, client)
	if calls.Load() != 2 {
		t.Fatal("the budget did not reopen after the rolling window")
	}
}

func TestProviderCooldownRespectsAccountLimit(t *testing.T) {
	headers := make(http.Header)
	headers.Set("X-Ratelimit-Requests-Remaining", "0")
	response := &http.Response{StatusCode: http.StatusOK, Header: headers}
	if got := providerCooldown(response, time.Now()); got != 24*time.Hour {
		t.Fatal("exhausted account quota was not honored", got)
	}
	response.StatusCode = http.StatusTooManyRequests
	headers.Del("X-Ratelimit-Requests-Remaining")
	headers.Set("Retry-After", fmt.Sprint(120))
	if got := providerCooldown(response, time.Now()); got != 2*time.Minute {
		t.Fatal("Retry-After was not honored", got)
	}
}
