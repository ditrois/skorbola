package scores

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const fixtureEndpoint = "https://v3.football.api-sports.io/fixtures"
const maxPayloadBytes = 12 << 20

type Client struct {
	key      string
	http     *http.Client
	endpoint string
	now      func() time.Time
}

func NewClient(key string) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	return &Client{
		key: strings.TrimSpace(key), endpoint: fixtureEndpoint, now: time.Now,
		http: &http.Client{
			Transport:     transport,
			Timeout:       12 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type providerFixture struct {
	Fixture struct {
		ID, Timestamp int64
		Status        struct {
			Short   string
			Elapsed *int
		}
	}
	League struct {
		ID            int64
		Country, Name string
	}
	Teams struct {
		Home, Away struct{ Name string }
	}
	Goals struct{ Home, Away *int }
}

func (c *Client) fetch(ctx context.Context, day string) ([]Fixture, time.Duration, error) {
	params := url.Values{"date": {day}, "timezone": {Timezone}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("x-apisports-key", c.key)
	req.Header.Set("Accept", "application/json")
	response, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("API-Football request: %w", err)
	}
	defer response.Body.Close()

	cooldown := providerCooldown(response, c.now())
	if response.StatusCode == http.StatusNoContent {
		return nil, cooldown, nil
	}
	if response.StatusCode != http.StatusOK {
		return nil, cooldown, fmt.Errorf("API-Football returned HTTP %d", response.StatusCode)
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxPayloadBytes+1))
	if err != nil {
		return nil, cooldown, fmt.Errorf("read API-Football response: %w", err)
	}
	if len(payload) > maxPayloadBytes {
		return nil, cooldown, fmt.Errorf("API-Football response exceeds the size limit")
	}
	fixtures, err := parseDay(payload, day)
	if err != nil && cooldown == 0 && hasProviderError(payload) {
		// A successful HTTP status can still contain a quota, plan, or credentials error.
		cooldown = time.Hour
	}
	return fixtures, cooldown, err
}

func providerCooldown(response *http.Response, now time.Time) time.Duration {
	if strings.TrimSpace(response.Header.Get("x-ratelimit-requests-remaining")) == "0" {
		return 24 * time.Hour
	}
	switch response.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return 6 * time.Hour
	case http.StatusTooManyRequests:
		value := response.Header.Get("Retry-After")
		if seconds, err := strconv.Atoi(value); err == nil && seconds >= 60 && seconds <= 86400 {
			return time.Duration(seconds) * time.Second
		}
		if until, err := http.ParseTime(value); err == nil && until.Sub(now) > time.Minute {
			return until.Sub(now)
		}
		return time.Hour
	default:
		return 0
	}
}

func hasProviderError(payload []byte) bool {
	var data struct{ Errors json.RawMessage }
	return json.Unmarshal(payload, &data) == nil && nonemptyErrors(data.Errors)
}

func nonemptyErrors(raw json.RawMessage) bool {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return false
	}
	var errorsObject map[string]json.RawMessage
	if json.Unmarshal(raw, &errorsObject) == nil {
		return len(errorsObject) > 0
	}
	var errorsList []json.RawMessage
	return json.Unmarshal(raw, &errorsList) != nil || len(errorsList) > 0
}

func parseDay(payload []byte, day string) ([]Fixture, error) {
	var data struct {
		Errors   json.RawMessage
		Paging   struct{ Total int }
		Response []providerFixture
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		return nil, fmt.Errorf("invalid API-Football response")
	}
	if nonemptyErrors(data.Errors) || data.Response == nil || data.Paging.Total > 1 {
		return nil, fmt.Errorf("API-Football did not return a complete fixture snapshot")
	}
	fixtures := make([]Fixture, 0)
	for _, row := range data.Response {
		if !strings.EqualFold(strings.TrimSpace(row.League.Country), "Indonesia") {
			continue
		}
		if row.Fixture.ID <= 0 || row.Fixture.Timestamp <= 0 || row.League.ID <= 0 ||
			strings.TrimSpace(row.League.Name) == "" || strings.TrimSpace(row.Teams.Home.Name) == "" ||
			strings.TrimSpace(row.Teams.Away.Name) == "" || strings.TrimSpace(row.Fixture.Status.Short) == "" {
			return nil, fmt.Errorf("API-Football returned an incomplete Indonesian fixture")
		}
		if Local(time.Unix(row.Fixture.Timestamp, 0)).Format(time.DateOnly) != day {
			continue
		}
		fixtures = append(fixtures, Fixture{
			ID: row.Fixture.ID, LeagueID: row.League.ID, Kickoff: row.Fixture.Timestamp,
			League: row.League.Name, Home: row.Teams.Home.Name, Away: row.Teams.Away.Name,
			Status: row.Fixture.Status.Short, HomeGoals: row.Goals.Home, AwayGoals: row.Goals.Away,
			Elapsed: row.Fixture.Status.Elapsed,
		})
	}
	return fixtures, nil
}
