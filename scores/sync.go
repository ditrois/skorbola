package scores

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.laravel.com/db"
)

const (
	dailyRequestLimit = 100
	budgetWindow      = 24*time.Hour + time.Minute
	retryDelay        = 30 * time.Minute
	leaseDuration     = 45 * time.Second
)

type claim struct {
	lease int64
	day   string
}

type dayState struct {
	Day       string
	FetchedAt int64
	RetryAt   int64
}

// Sync performs at most one provider request per cron tick, with a shared
// SQLite lease and a budget consumed before the network request begins.
func (c *Client) Sync(ctx context.Context) error {
	if c.key == "" {
		return nil
	}
	now := c.now()
	due, err := dueDay(ctx, now)
	if err != nil || due == "" {
		return err
	}

	task, err := reserve(ctx, now)
	if err != nil || task.day == "" {
		return err
	}
	fixtures, cooldown, fetchErr := c.fetch(ctx, task.day)
	saveErr := finish(ctx, task, c.now(), fixtures, cooldown, fetchErr)
	return errors.Join(fetchErr, saveErr)
}

func reserve(ctx context.Context, now time.Time) (claim, error) {
	return db.TransactionValue(ctx, func(ctx context.Context) (claim, error) {
		result, err := db.Exec(ctx, `update score_sync set lease=lease+1,busy_until=?
			where id=1 and busy_until<=? and blocked_until<=?
			and (select count(*) from api_requests where requested_at>?) < ?`,
			now.Add(leaseDuration).Unix(), now.Unix(), now.Unix(), now.Add(-budgetWindow).Unix(), dailyRequestLimit)
		if err != nil {
			return claim{}, err
		}
		count, err := result.RowsAffected()
		if err != nil || count == 0 {
			return claim{}, err
		}

		day, err := dueDay(ctx, now)
		if err != nil {
			return claim{}, err
		}
		if day == "" {
			_, err := db.Exec(ctx, "update score_sync set busy_until=0 where id=1")
			return claim{}, err
		}
		if _, err := db.Exec(ctx, `insert into score_days(day,retry_at) values(?,?)
			on conflict(day) do update set retry_at=excluded.retry_at`, day, now.Add(retryDelay).Unix()); err != nil {
			return claim{}, err
		}
		if _, err := db.Exec(ctx, "insert into api_requests(requested_at) values(?)", now.Unix()); err != nil {
			return claim{}, err
		}
		if _, err := db.Exec(ctx, "delete from api_requests where requested_at<?", now.Add(-7*24*time.Hour).Unix()); err != nil {
			return claim{}, err
		}
		lease, err := db.SelectOne[int64](ctx, "select lease from score_sync where id=1")
		return claim{day: day, lease: lease}, err
	})
}

func finish(ctx context.Context, task claim, now time.Time, fixtures []Fixture, cooldown time.Duration, fetchErr error) error {
	return db.Transaction(ctx, func(ctx context.Context) error {
		blockedUntil := int64(0)
		if cooldown > 0 {
			blockedUntil = now.Add(cooldown).Unix()
		}
		result, err := db.Exec(ctx, "update score_sync set busy_until=0,blocked_until=? where id=1 and lease=?",
			blockedUntil, task.lease)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return fmt.Errorf("score sync lease expired before saving")
		}
		if fetchErr != nil {
			return nil
		}

		if _, err := db.Exec(ctx, "delete from fixtures where day=?", task.day); err != nil {
			return err
		}
		for _, f := range fixtures {
			if _, err := db.Exec(ctx, `insert into fixtures(id,day,league_id,kickoff,league,home,away,status,home_goals,away_goals,elapsed)
				values(?,?,?,?,?,?,?,?,?,?,?) on conflict(id) do update set day=excluded.day,league_id=excluded.league_id,
				kickoff=excluded.kickoff,league=excluded.league,home=excluded.home,away=excluded.away,status=excluded.status,
				home_goals=excluded.home_goals,away_goals=excluded.away_goals,elapsed=excluded.elapsed`,
				f.ID, task.day, f.LeagueID, f.Kickoff, f.League, f.Home, f.Away, f.Status, f.HomeGoals, f.AwayGoals, f.Elapsed); err != nil {
				return err
			}
		}
		_, err = db.Exec(ctx, "update score_days set fetched_at=?,retry_at=0 where day=?", now.Unix(), task.day)
		return err
	})
}

func dueDay(ctx context.Context, now time.Time) (string, error) {
	local := Local(now)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, zone)
	dates := []time.Time{today, today.AddDate(0, 0, -1), today.AddDate(0, 0, 1), today.AddDate(0, 0, -2)}
	states, err := db.Select[dayState](ctx, "select day,fetched_at,retry_at from score_days where day between ? and ?",
		dates[3].Format(time.DateOnly), dates[2].Format(time.DateOnly))
	if err != nil {
		return "", err
	}
	known := make(map[string]dayState, len(states))
	for _, state := range states {
		known[state.Day] = state
	}
	for _, date := range dates {
		day := date.Format(time.DateOnly)
		state := known[day]
		if now.Unix() < state.RetryAt {
			continue
		}
		if state.FetchedAt == 0 {
			// Backfill yesterday once. Earlier days are only revisited if we already know about an unresolved match.
			if !date.Equal(dates[3]) {
				return day, nil
			}
			continue
		}
		if date.Equal(today) && state.FetchedAt < today.Unix() {
			return day, nil
		}
		if date.After(today) || now.Unix()-state.FetchedAt < int64(5*time.Minute/time.Second) {
			continue
		}
		fixtures, err := fixturesForDay(ctx, day)
		if err != nil {
			return "", err
		}
		sinceSync := now.Sub(time.Unix(state.FetchedAt, 0))
		for _, fixture := range fixtures {
			interval := refreshInterval(fixture, now)
			if interval > 0 && sinceSync >= interval {
				return day, nil
			}
		}
	}
	return "", nil
}

func refreshInterval(f Fixture, now time.Time) time.Duration {
	sinceKickoff := now.Sub(time.Unix(f.Kickoff, 0))
	if sinceKickoff < 0 || sinceKickoff >= 48*time.Hour {
		return 0
	}
	switch {
	case f.InPlay() && sinceKickoff < 3*time.Hour, f.Status == "NS" && sinceKickoff < 25*time.Minute:
		return 5 * time.Minute
	case (f.InPlay() || f.Status == "NS") && sinceKickoff < 3*time.Hour:
		return 20 * time.Minute
	case f.InPlay(), f.Status == "NS", f.Status == "SUSP":
		return 3 * time.Hour
	default:
		return 0
	}
}
