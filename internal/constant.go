package internal

import (
	"log"
	"os"
	"time"
)

var (
	Port    = os.Getenv("PORT")
	SiteURL = os.Getenv("SITE_URL")

	TimeFormat = "2006-01-02 15:04:05"
	TimeZone   = time.FixedZone("CST", 8*3600)

	// 本地调试模式，跳过OAuth登录
	DebugMode = os.Getenv("DEBUG_MODE") == "true"
	// 默认邮箱，运行时必须指定
	DefaultEmail = getRequiredEnv("DEFAULT_EMAIL")
	// 阅读代理服务 URL 模板，使用 %s 作为文章链接的占位符
	ReadabilityURLTemplate = os.Getenv("READABILITY_URL_TEMPLATE")

	// RSSHub 实例地址，用于 Explore 页面浏览与一键订阅
	RSSHubURL = orenv("RSSHUB_URL", "https://rsshub.app")

	// 可选的 Google Reader / FreshRSS API 密码（未在 Preferences 中设置时作为默认用户回退）
	GReaderPassword = os.Getenv("GREADER_PASSWORD")
)

func getRequiredEnv(key string) string {
	value := os.Getenv(key)
	if value == "" {
		log.Fatalf("Environment variable %s is required but not set", key)
	}
	return value
}
