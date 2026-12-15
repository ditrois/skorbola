package scores

import (
	"context"
	"database/sql"
	"errors"
	"time"
	_ "time/tzdata"

	"go.laravel.com/db"
)

const Timezone = "Asia/Makassar"
const ScoreZone = "WITA"

var zone = func() *time.Location {
	z, err := time.LoadLocation(Timezone)
	if err != nil {
		panic(err)
	}
	return z
}()

func Local(t time.Time) time.Time {
	return t.In(zone)
}

type Fixture struct {
	ID, LeagueID, Kickoff         int64
	League, Home, Away, Status    string
	HomeGoals, AwayGoals, Elapsed *int
}

func (f Fixture) InPlay() bool {
	switch f.Status {
	case "1H", "HT", "2H", "ET", "BT", "P", "LIVE", "INT":
		return true
	default:
		return false
	}
}

func (f Fixture) Finished() bool {
	switch f.Status {
	case "FT", "AET", "PEN", "AWD", "WO":
		return true
	default:
		return false
	}
}

type Day struct {
	LastFetched int64
	Fixtures    []Fixture
}

// ReadDay is used by public pages. It reads only SQLite and never calls the provider.
func ReadDay(ctx context.Context, date string) (Day, error) {
	return db.TransactionValue(ctx, func(ctx context.Context) (Day, error) {
		fetched, err := db.SelectOne[int64](ctx, "select fetched_at from score_days where day=?", date)
		if errors.Is(err, sql.ErrNoRows) {
			return Day{}, nil
		}
		if err != nil {
			return Day{}, err
		}
		fixtures, err := fixturesForDay(ctx, date)
		return Day{LastFetched: fetched, Fixtures: fixtures}, err
	})
}

func fixturesForDay(ctx context.Context, date string) ([]Fixture, error) {
	return db.Select[Fixture](ctx, `select id,league_id,kickoff,league,home,away,status,home_goals,away_goals,elapsed
		from fixtures where day=? order by league,league_id,kickoff,id`, date)
}

var Migrations = []db.Migration{
	{Name: "2026_12_15_000000_create_scoreboard", Run: createScoreboard},
}

func createScoreboard(ctx context.Context) error {
	for _, statement := range []string{
		`create table fixtures (
			id integer primary key, day text not null, league_id integer not null, kickoff integer not null,
			league text not null, home text not null, away text not null, status text not null,
			home_goals integer, away_goals integer, elapsed integer
		)`,
		"create index fixtures_day on fixtures(day,league,league_id,kickoff)",
		"create table score_days(day text primary key, fetched_at integer not null default 0, retry_at integer not null default 0)",
		"create table api_requests(id integer primary key, requested_at integer not null)",
		"create index api_requests_time on api_requests(requested_at)",
		`create table score_sync(id integer primary key check(id=1), lease integer not null default 0,
			busy_until integer not null default 0, blocked_until integer not null default 0)`,
		"insert into score_sync(id) values(1)",
	} {
		if _, err := db.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
