package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// GET /api/dashboard
func (a *App) handleDashboard(c *gin.Context) {
	stats, err := a.DB.DashboardStats()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "dashboard unavailable"})
		return
	}
	stats["running_sites"] = a.PM.GetRunningCount()
	c.JSON(http.StatusOK, stats)
}

// GET /api/ua-profiles
func (a *App) handleUAProfiles(c *gin.Context) {
	profiles := make([]UAProfile, 0, len(uaProfiles))
	for _, p := range uaProfiles {
		profiles = append(profiles, p)
	}
	c.JSON(http.StatusOK, profiles)
}

// GET /api/events (SSE)
func (a *App) handleSSE(c *gin.Context) {
	value, _ := c.Get(panelIdentityKey)
	identity, ok := value.(panelIdentity)
	if !ok {
		c.Status(http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithDeadline(c.Request.Context(), identity.expiresAt)
	defer cancel()

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("Connection", "keep-alive")
	c.Writer.Flush()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	send := func() bool {
		err := a.sendPanelSSEEvent(ctx, c, identity)
		if err != nil && ctx.Err() == nil && !errors.Is(err, sql.ErrNoRows) {
			log.Printf("send SSE event: %v", err)
		}
		return err == nil
	}
	if !send() {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}

func (a *App) sendPanelSSEEvent(ctx context.Context, c *gin.Context, identity panelIdentity) error {
	var total, online int
	var traffic int64
	// Check the credential against the same SQLite snapshot as the aggregate.
	// This adds one indexed row check, not a separate query per listener/tick.
	// EXISTS is independent of site rows, so a valid empty dashboard still returns zeros.
	if err := a.DB.DB.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN enabled = 1 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(traffic_used), 0)
		FROM sites
		HAVING EXISTS (SELECT 1 FROM users WHERE id = ? AND password_hash = ?)
	`, identity.id, identity.passwordHash).Scan(&total, &online, &traffic); err != nil {
		return err // sql.ErrNoRows means that the session was revoked.
	}
	data, err := json.Marshal(gin.H{
		"total_sites":    total,
		"online_sites":   online,
		"total_traffic":  traffic,
		"running_sites":  a.PM.GetRunningCount(),
		"total_requests": a.PM.GetTotalRequests(),
		"uptime_seconds": int(time.Since(startTime).Seconds()),
		"live_sites":     a.PM.GetLiveSiteStats(),
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(c.Writer, "data: %s\n\n", data); err != nil {
		return err
	}
	c.Writer.Flush()
	return nil
}
