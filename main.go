package main

import (
	"app/scores"
	"app/site"
	"context"
	"os"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
)

func options() laravel.Options {
	return laravel.Options{
		Routes: laravel.Routes{Health: "/up", Bare: func(router *routing.Router, _ *config.Config) {
			router.Get("/", site.Index)
			router.Get("/assets/skorbola.css", site.CSS)
		}},
		Drivers:    []db.Driver{sqlite.Driver},
		Migrations: scores.Migrations,
		Views:      site.Views,
		Configure: func(cfg *config.Config, _ *config.Env) {
			cfg.Database.Init = []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"}
		},
		Schedule: func(_ context.Context, scheduler *schedule.Schedule) {
			key := os.Getenv("API_FOOTBALL_KEY")
			if key != "" {
				client := scores.NewClient(key)
				scheduler.Call("skorbola:sync", client.Sync).EveryMinute()
			}
		},
	}
}

func main() {
	laravel.Run(options())
}
