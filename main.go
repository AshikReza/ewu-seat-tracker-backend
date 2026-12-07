package main

import (
	"log"
	"net/http"
	"time"

	"ewu-portal/backend/accounts"
	"ewu-portal/backend/api"
	"ewu-portal/backend/config"
)

func main() {
	config.Load()
	log.Println("EWU Course Seat Tracker Backend Starting...")
	log.Printf("Default poll interval: %d minutes", config.App.PollIntervalMinutes)

	cloud := accounts.NewPersistenceFromEnv("data")
	mgr := accounts.NewManager(cloud, "")

	// If legacy .env credentials exist, initialize and start the default monitor automatically
	if config.App.EWUUsername != "" && config.App.EWUPassword != "" {
		def := mgr.DefaultAccount()
		if !def.Store.HasPortalCredentials() {
			def.Store.SetPortalCredentials(config.App.EWUUsername, config.App.EWUPassword)
		}
		def.Monitor.Start()
	}

	router := api.SetupRouterWithManager(mgr)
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
