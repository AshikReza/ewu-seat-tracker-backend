package main

import (
	"log"

	"ewu-portal/backend/api"
	"ewu-portal/backend/config"
	"ewu-portal/backend/monitor"
	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"
)

func main() {
	// Load configuration
	config.Load()
	log.Println("EWU Course Seat Tracker Backend Starting...")
	log.Printf("Polling every %d minutes", config.App.PollIntervalMinutes)

	// Initialize data store
	store.Init(
		config.App.NotificationEmail,
		config.App.PollIntervalMinutes,
		140, // Default: Summer-2026 (latest active semester)
	)

	// Create scraper client (login happens asynchronously in the monitor loop and on-demand)
	client := scraper.NewClient()

	// Initialize and start monitor (performs initial portal login in background)
	monitor.Init(client)
	monitor.Global.Start()

	// Setup and run HTTP server immediately so localhost:8080 is ready without waiting for portal login
	router := api.SetupRouter(client)
	addr := ":" + config.App.Port
	log.Printf("API Server listening on http://localhost%s", addr)
	if err := router.Run(addr); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
