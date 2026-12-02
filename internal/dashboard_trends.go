package internal

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

type trafficTrendPoint struct {
	Start    int64 `json:"start"`
	BytesIn  int64 `json:"bytes_in"`
	BytesOut int64 `json:"bytes_out"`
}

type trafficTrend struct {
	Range         string              `json:"range"`
	BucketSeconds int64               `json:"bucket_seconds"`
	Points        []trafficTrendPoint `json:"points"`
	HasData       bool                `json:"has_data"`
}

func trafficHourUTC(t time.Time) string {
	return t.UTC().Truncate(time.Hour).Format(time.RFC3339)
}

func trafficTrendWindow(period string) (bucket time.Duration, count int) {
	switch period {
	case "24h":
		return time.Hour, 24
	case "7d":
		return time.Hour, 7 * 24
	case "30d":
		return 24 * time.Hour, 30
	default:
		return 0, 0
	}
}

func (d *DB) readTrafficTrend(ctx context.Context, now time.Time, period string, siteID int64) (trafficTrend, error) {
	bucket, count := trafficTrendWindow(period)
	end := now.UTC().Truncate(bucket).Add(bucket)
	start := end.Add(-time.Duration(count) * bucket)
	seconds := int64(bucket / time.Second)
	result := trafficTrend{Range: period, BucketSeconds: seconds, Points: make([]trafficTrendPoint, count)}
	for i := range result.Points {
		result.Points[i].Start = start.Unix() + int64(i)*seconds
	}

	// Earlier versions used the same timestamp string for both local Master
	// hours and UTC Relay hours. Only records with the explicit UTC format can
	// be charted reliably. Keep those legacy rows intact for existing accounting.
	query := `SELECT (unixepoch(recorded_at) / ?) * ? AS bucket, SUM(bytes_in), SUM(bytes_out)
		FROM traffic_logs
		WHERE recorded_at >= ? AND recorded_at < ? AND substr(recorded_at, 11, 1) = 'T'`
	args := []any{seconds, seconds, trafficHourUTC(start), trafficHourUTC(end)}
	if siteID != 0 {
		query += ` AND site_id = ?`
		args = append(args, siteID)
	}
	rows, err := d.DB.QueryContext(ctx, query+` GROUP BY bucket`, args...)
	if err != nil {
		return trafficTrend{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var point trafficTrendPoint
		if err := rows.Scan(&point.Start, &point.BytesIn, &point.BytesOut); err != nil {
			return trafficTrend{}, err
		}
		index := (point.Start - start.Unix()) / seconds
		if index >= 0 && index < int64(count) {
			result.Points[index] = point
			result.HasData = result.HasData || point.BytesIn != 0 || point.BytesOut != 0
		}
	}
	return result, rows.Err()
}

func (a *App) handleTrafficTrend(c *gin.Context) {
	period := c.DefaultQuery("range", "24h")
	if _, count := trafficTrendWindow(period); count == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "range 必须是 24h、7d 或 30d"})
		return
	}
	var siteID int64
	if value, ok := c.GetQuery("site_id"); ok {
		var err error
		siteID, err = strconv.ParseInt(value, 10, 64)
		if err != nil || siteID <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效站点 ID"})
			return
		}
	}
	result, err := a.DB.readTrafficTrend(c.Request.Context(), time.Now(), period, siteID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取流量趋势失败"})
		return
	}
	c.JSON(http.StatusOK, result)
}
