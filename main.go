package main

import (
	"log"
	"net/http"
	"time"

	"ewu-portal/backend/api"
	"ewu-portal/backend/config"
	"ewu-portal/backend/monitor"
	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"
)

func main() {
	config.Load()
	log.Println("EWU Course Seat Tracker Backend Starting...")
	log.Printf("Polling every %d minutes", config.App.PollIntervalMinutes)

	store.Init(
		config.App.NotificationEmail,
		config.App.PollIntervalMinutes,
		140, // Default: Summer-2026 (latest active semester)
	)

	client := scraper.NewClient()
	client.SetCredentialsProvider(store.Global.GetPortalCredentials)

	monitor.Init(client)
	monitor.Global.Start()

	router := api.SetupRouter(client)
	addr := ":" + config.App.Port
	srv := &http.Server{
		Addr:              addr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	log.Printf("API Server listening on http://localhost%s", addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Server failed: %v", err)
	}
}
