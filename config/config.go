package config

import (
	"log"
	"os"
	"strconv"

	"github.com/joho/godotenv"
)

type Config struct {
	EWUUsername           string
	EWUPassword           string
	SMTPHost              string
	SMTPPort              int
	SMTPUser              string
	SMTPPass              string
	NotificationEmail     string
	Port                  string
	PollIntervalMinutes   int
}

var App *Config

func Load() {
	if err := godotenv.Load(); err != nil {
		log.Println("No .env file found, reading from environment")
	}

	smtpPort, _ := strconv.Atoi(getEnv("SMTP_PORT", "587"))
	pollInterval, _ := strconv.Atoi(getEnv("POLL_INTERVAL_MINUTES", "4"))

	App = &Config{
		EWUUsername:         getEnv("EWU_USERNAME", ""),
		EWUPassword:         getEnv("EWU_PASSWORD", ""),
		SMTPHost:            getEnv("SMTP_HOST", "smtp.gmail.com"),
		SMTPPort:            smtpPort,
		SMTPUser:            getEnv("SMTP_USER", ""),
		SMTPPass:            getEnv("SMTP_PASS", ""),
		NotificationEmail:   getEnv("NOTIFICATION_EMAIL", ""),
		Port:                getEnv("PORT", "8080"),
		PollIntervalMinutes: pollInterval,
	}
}

// Update saves new values back to the .env file
func Update(key, value string) error {
	envMap, err := godotenv.Read(".env")
	if err != nil {
		envMap = make(map[string]string)
	}
	envMap[key] = value
	if err := godotenv.Write(envMap, ".env"); err != nil {
		return err
	}
	// Reload
	Load()
	return nil
}

func getEnv(key, fallback string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fallback
}
