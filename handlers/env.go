package handlers

import (
	"os"
	"strings"
)

var defaultPixivProxy = getEnv("PIXIV_PROXY", "http://127.0.0.1:7890")

func getEnv(key string, fallback string) string {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return fallback
	}
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	return value
}
