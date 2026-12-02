package internal

import (
	"net/http"

	"meridian/internal/selfupdate"

	"github.com/gin-gonic/gin"
)

// handleUpdateCheck reports the current panel version and the latest GitHub
// release. GET /api/admin/update/check (panel JWT)
func (a *App) handleUpdateCheck(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	result := manualUpdate(panelManualUpdate)
	result["current"] = a.Version
	if a.Releases == nil {
		result["error"] = "未配置版本查询"
		c.JSON(http.StatusServiceUnavailable, result)
		return
	}
	latest, err := a.Releases.LatestVersion(c.Request.Context())
	if err != nil {
		result["error"] = "无法查询最新发布版本，请稍后重试"
		c.JSON(http.StatusBadGateway, result)
		return
	}
	n, comparable := selfupdate.CompareStable(latest, a.Version)
	result["latest"] = latest
	result["comparable"] = comparable
	result["update_available"] = comparable && n > 0
	if !comparable {
		result["reason"] = "当前构建的版本无法自动比较，请在发布页手动核对。"
	}
	c.JSON(http.StatusOK, result)
}

// handleAdminSettings returns read-only panel information for the settings
// dialog. GET /api/admin/settings (panel JWT)
func (a *App) handleAdminSettings(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"version":           a.Version,
		"panel_url":         requestPanelURL(c),
		"route_prefix":      a.RoutePrefix,
		"relay_api_enabled": a.RelayToken != "",
		"geolite_enabled":   a.GeoLite != nil,
	})
}

// handleRepoInfo returns GitHub repository metadata for the About dialog.
// GET /api/admin/repo-info (panel JWT). Returns 200 with an error field so
// the dialog degrades gracefully when GitHub is unreachable.
func (a *App) handleRepoInfo(c *gin.Context) {
	if a.Releases == nil {
		c.JSON(http.StatusOK, gin.H{"error": "repository info unavailable"})
		return
	}
	info, err := a.Releases.RepoInfo(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"error": "无法获取仓库信息"})
		return
	}
	c.JSON(http.StatusOK, info)
}

const panelManualUpdate = "请在 Master 主机运行 bash install.sh update；Windows 请从 GitHub Releases 下载并手动更新。"
const relayManualUpdate = "请在对应节点主机运行 bash install-relay.sh update。"

func manualUpdate(reason string) gin.H {
	return gin.H{"status": "manual_required", "available": false, "update_available": false, "reason": reason}
}

func rejectOnlineUpdate(c *gin.Context, reason string) {
	c.Header("Cache-Control", "no-store")
	result := manualUpdate(reason)
	result["error"] = reason
	c.JSON(http.StatusConflict, result)
}

// Keep the endpoint for older panels but never imply that a job was accepted.
func (a *App) handleUpdateStart(c *gin.Context) {
	rejectOnlineUpdate(c, panelManualUpdate)
}
