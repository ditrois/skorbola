package site

import (
	"app/scores"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/web"
)

//go:embed views
var templates embed.FS

//go:embed scoreboard.css
var stylesheet string

var Views, _ = fs.Sub(templates, "views")

type link struct {
	Title, Detail, URL string
	Active             bool
}

type match struct {
	Home, Away               string
	HomeMark, AwayMark       string
	HomeGoals, AwayGoals     string
	Time, Status, StatusType string
}

type group struct {
	ID      int64
	Title   string
	Matches []match
}

type page struct {
	Title, DayLabel, LastUpdate, TodayURL, RefreshURL, Zone string
	Cached, Filtered, IsToday                               bool
	Total, Live, Finished                                   int
	Dates, Filters                                          []link
	Groups                                                  []group
}

var days = []string{"Minggu", "Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu"}
var months = []string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}

func dayLabel(t time.Time) string {
	return fmt.Sprintf("%s, %d %s", days[t.Weekday()], t.Day(), months[t.Month()-1])
}

func dateLink(day, status string) string {
	params := url.Values{"tanggal": {day}}
	if status != "semua" {
		params.Set("status", status)
	}
	return "/?" + params.Encode()
}

func Index(r *web.Request) *web.Response {
	now := scores.Local(date.Now(r))
	today := now.Format(time.DateOnly)
	query := r.URL.Query()
	selected := query.Get("tanggal")
	if selected == "" {
		selected = today
	}
	day, err := time.ParseInLocation(time.DateOnly, selected, now.Location())
	if err != nil || day.Format(time.DateOnly) != selected {
		return web.Abort(http.StatusBadRequest)
	}

	filter := query.Get("status")
	if filter == "" {
		filter = "semua"
	}
	switch filter {
	case "semua", "live", "selesai", "jadwal":
	default:
		return web.Abort(http.StatusBadRequest)
	}

	data, err := scores.ReadDay(r, selected)
	if err != nil {
		return web.Fail(err)
	}
	view := page{
		Title: "SkorBola | Skor & Jadwal Sepak Bola Indonesia", DayLabel: dayLabel(day), Zone: scores.ScoreZone,
		TodayURL: dateLink(today, "semua"), RefreshURL: dateLink(selected, filter), IsToday: selected == today,
		Cached: data.LastFetched > 0, Filtered: filter != "semua", Total: len(data.Fixtures),
	}
	if view.Cached {
		last := scores.Local(time.Unix(data.LastFetched, 0))
		view.LastUpdate = fmt.Sprintf("%d %s, %s %s", last.Day(), months[last.Month()-1], last.Format("15:04"), view.Zone)
	}
	view.Dates = []link{
		{Title: "‹", Detail: "Hari sebelumnya", URL: dateLink(day.AddDate(0, 0, -1).Format(time.DateOnly), filter)},
	}
	for offset := -2; offset <= 2; offset++ {
		value := day.AddDate(0, 0, offset)
		label := days[value.Weekday()]
		if value.Format(time.DateOnly) == today {
			label = "Hari ini"
		}
		view.Dates = append(view.Dates, link{Title: label, Detail: fmt.Sprintf("%d %s", value.Day(), months[value.Month()-1]),
			URL: dateLink(value.Format(time.DateOnly), filter), Active: offset == 0})
	}
	view.Dates = append(view.Dates, link{Title: "›", Detail: "Hari berikutnya", URL: dateLink(day.AddDate(0, 0, 1).Format(time.DateOnly), filter)})
	for _, item := range []struct{ Name, Key string }{
		{"Semua", "semua"}, {"Sedang laga", "live"}, {"Selesai", "selesai"}, {"Jadwal", "jadwal"},
	} {
		view.Filters = append(view.Filters, link{Title: item.Name, URL: dateLink(selected, item.Key), Active: filter == item.Key})
	}
	groupIndex := map[int64]int{}
	for _, fixture := range data.Fixtures {
		if fixture.InPlay() {
			view.Live++
		}
		if fixture.Finished() {
			view.Finished++
		}
		if !showFixture(fixture, filter) {
			continue
		}
		i, ok := groupIndex[fixture.LeagueID]
		if !ok {
			i = len(view.Groups)
			groupIndex[fixture.LeagueID] = i
			view.Groups = append(view.Groups, group{ID: fixture.LeagueID, Title: fixture.League})
		}
		view.Groups[i].Matches = append(view.Groups[i].Matches, present(fixture))
	}
	return web.View("board", view).WithHeader("Cache-Control", "public, max-age=30").
		WithHeader("X-Content-Type-Options", "nosniff").
		WithHeader("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
}

func showFixture(f scores.Fixture, filter string) bool {
	switch filter {
	case "live":
		return f.InPlay()
	case "selesai":
		return f.Finished()
	case "jadwal":
		return f.Status == "NS" || f.Status == "TBD" || f.Status == "PST"
	default:
		return true
	}
}

func teamMark(name string) string {
	var mark []rune
	for _, word := range strings.Fields(strings.ToUpper(name)) {
		for _, c := range word {
			mark = append(mark, c)
			break
		}
		if len(mark) == 2 {
			break
		}
	}
	return string(mark)
}

func goalText(value *int) string {
	if value == nil {
		return "–"
	}
	return strconv.Itoa(*value)
}

func present(f scores.Fixture) match {
	m := match{Home: f.Home, Away: f.Away, HomeMark: teamMark(f.Home), AwayMark: teamMark(f.Away),
		HomeGoals: goalText(f.HomeGoals), AwayGoals: goalText(f.AwayGoals),
		Time: scores.Local(time.Unix(f.Kickoff, 0)).Format("15:04"), StatusType: "scheduled", Status: "Jadwal"}
	switch {
	case f.Status == "HT":
		m.Status, m.StatusType = "Jeda babak", "live"
	case f.InPlay():
		m.Status, m.StatusType = "Live", "live"
		if f.Elapsed != nil && *f.Elapsed > 0 {
			m.Status = fmt.Sprintf("%d′", *f.Elapsed)
		}
	case f.Finished():
		m.Status, m.StatusType = "Selesai", "finished"
	case f.Status == "TBD":
		m.Status, m.Time = "Waktu menyusul", "–"
	case f.Status == "PST":
		m.Status = "Ditunda"
	case f.Status == "CANC" || f.Status == "ABD":
		m.Status = "Dibatalkan"
	case f.Status == "SUSP":
		m.Status = "Dihentikan"
	case f.Status != "NS":
		m.Status = "Status belum pasti"
	}
	return m
}

func CSS(_ *web.Request) *web.Response {
	return web.Text(stylesheet).
		WithHeader("Content-Type", "text/css; charset=utf-8").
		WithHeader("Cache-Control", "public, max-age=3600")
}
