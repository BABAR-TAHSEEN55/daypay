package main

import (
	"log/slog"
	"time"

	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/config"
	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/logging"
)

// config is everything that wallets service reads from it's environment

type Config struct {
	Env              string
	HTTPAddr         string
	ShutDownInterval time.Duration
	LogLevel         slog.Level
	LogFormat        string
	DBURL            string
	DbMaxConnx       int
}

func loadConfig(env *config.ENV) (Config, error) {
	c := Config{
		Env:              env.OneOf("APP_ENV", "development", "development", "production"),
		HTTPAddr:         env.String("WALLET_HTTP_ADDR", ":8081"),
		ShutDownInterval: env.Duration("WALLET_SHUTDOWN_TIMEOUT", 10*time.Second),
		LogLevel:         config.Parse(env, "LOG_LEVEL", slog.LevelInfo, logging.ParseLevel),
		DBURL:            env.Required("WALLET_DATABASE_URL"),
		DbMaxConnx:       env.Int("WALLET_DB_CONNS", 10),
	}
	format := "text"
	if c.Env == "production" {
		format = "json"
	}
	c.LogFormat = env.OneOf("LOG_FORMAT", format, "text", "json")
	if c.DbMaxConnx < 1 || c.DbMaxConnx > 100 {
		env.Invalid("WALLET_DB_CONNS", "Must be between 1 and 100")
	}
	return c, env.Err()
}
