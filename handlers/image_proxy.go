package handlers

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/rs/zerolog/log"
)

const imageProxyCacheControl = "public, max-age=31536000, s-maxage=31536000, immutable"

var imageProxyHTTPClient = &http.Client{
	Transport: buildPixivTransport(defaultPixivProxy),
	Timeout:   2 * time.Minute,
}

type proxiedImageMetadata struct {
	ContentType string `json:"content_type"`
}

func proxyPixivImage(ctx *fiber.Ctx) error {
	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	rawURL := strings.TrimSpace(ctx.Query("url"))
	if rawURL == "" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "缺少图片地址", nil)
	}

	targetURL, err := url.Parse(rawURL)
	if err != nil || targetURL.Scheme == "" || targetURL.Host == "" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "图片地址无效", nil)
	}

	if targetURL.Scheme != "http" && targetURL.Scheme != "https" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "仅支持 http 或 https 图片地址", nil)
	}

	if !isAllowedPixivAssetHost(targetURL.Hostname()) {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "仅允许代理 Pixiv 图片资源", nil)
	}

	cacheFilePath, metadataFilePath, err := resolveImageProxyCachePaths(targetURL.String())
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, fmt.Sprintf("初始化图片缓存失败: %v", err), nil)
	}

	if fileInfo, statErr := os.Stat(cacheFilePath); statErr == nil && !fileInfo.IsDir() {
		return serveCachedProxyFile(ctx, cacheFilePath, metadataFilePath)
	}

	req, err := http.NewRequest(http.MethodGet, targetURL.String(), nil)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, fmt.Sprintf("创建图片请求失败: %v", err), nil)
	}

	if err = setPixivHeadersWithCookie(req, pixivCtx.Cookie, ""); err != nil {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, fmt.Sprintf("设置图片请求头失败: %v", err), nil)
	}
	req.Header.Set("Referer", "https://www.pixiv.net/")
	req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")

	resp, err := imageProxyHTTPClient.Do(req)
	if err != nil {
		log.Warn().Err(err).Str("url", targetURL.String()).Msg("Failed to fetch proxied Pixiv image")
		return ctx.Status(fiber.StatusBadGateway).SendString("failed to fetch upstream image")
	}

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		_ = resp.Body.Close()
		log.Warn().
			Str("url", targetURL.String()).
			Int("status", resp.StatusCode).
			Str("body", string(bodyBytes)).
			Msg("Pixiv image proxy received non-OK status")

		if resp.StatusCode == http.StatusNotFound {
			return ctx.SendStatus(fiber.StatusNotFound)
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return ctx.SendStatus(fiber.StatusUnauthorized)
		}
		return ctx.Status(fiber.StatusBadGateway).SendString("upstream image request failed")
	}

	copyProxyHeader(ctx, resp, "Content-Type")
	copyProxyHeader(ctx, resp, "Content-Length")
	copyProxyHeader(ctx, resp, "Content-Encoding")
	copyProxyHeader(ctx, resp, "Last-Modified")
	copyProxyHeader(ctx, resp, "ETag")
	copyProxyHeader(ctx, resp, "Accept-Ranges")
	ctx.Set("Cache-Control", imageProxyCacheControl)
	ctx.Set("Content-Disposition", "inline")

	return streamProxyResponseAndPersistCache(ctx, resp, cacheFilePath, metadataFilePath, targetURL.String())
}

func buildPixivTransport(proxyStr string) *http.Transport {
	transport := &http.Transport{
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          getEnvInt("PIXIV_HELPER_IMAGE_MAX_IDLE_CONNS", 256),
		MaxIdleConnsPerHost:   getEnvInt("PIXIV_HELPER_IMAGE_MAX_IDLE_PER_HOST", 128),
		MaxConnsPerHost:       getEnvInt("PIXIV_HELPER_IMAGE_MAX_CONNS_PER_HOST", 64),
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if strings.TrimSpace(proxyStr) == "" {
		return transport
	}

	proxyURL, err := url.Parse(proxyStr)
	if err != nil {
		log.Warn().Err(err).Str("proxy", proxyStr).Msg("Failed to parse PIXIV_PROXY, continuing without proxy")
		return transport
	}

	transport.Proxy = http.ProxyURL(proxyURL)
	return transport
}

func getEnvInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func copyProxyHeader(ctx *fiber.Ctx, resp *http.Response, headerName string) {
	value := strings.TrimSpace(resp.Header.Get(headerName))
	if value != "" {
		ctx.Set(headerName, value)
	}
}

func isAllowedPixivAssetHost(host string) bool {
	normalizedHost := strings.ToLower(strings.TrimSpace(host))
	return normalizedHost == "pximg.net" ||
		strings.HasSuffix(normalizedHost, ".pximg.net") ||
		normalizedHost == "pixiv.net" ||
		strings.HasSuffix(normalizedHost, ".pixiv.net")
}

func resolveImageProxyCachePaths(rawURL string) (string, string, error) {
	cacheRoot := strings.TrimSpace(imageCacheRoot)
	if cacheRoot == "" {
		return "", "", fmt.Errorf("PIXIV_HELPER_CACHE_DIR is empty")
	}

	sum := sha1.Sum([]byte(rawURL))
	cacheKey := hex.EncodeToString(sum[:])
	cacheDir := filepath.Join(cacheRoot, "proxy", cacheKey[:2], cacheKey[2:4])
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", "", err
	}

	cacheFilePath := filepath.Join(cacheDir, cacheKey+".img")
	metadataFilePath := filepath.Join(cacheDir, cacheKey+".json")
	return cacheFilePath, metadataFilePath, nil
}

func persistProxyCacheFile(resp *http.Response, cacheFilePath string, metadataFilePath string) error {
	tempFile, err := os.CreateTemp(filepath.Dir(cacheFilePath), "pixiv-proxy-*.tmp")
	if err != nil {
		return err
	}
	tempPath := tempFile.Name()
	defer func() {
		_ = tempFile.Close()
		_ = os.Remove(tempPath)
	}()

	if _, err = io.Copy(tempFile, resp.Body); err != nil {
		return err
	}
	if err = tempFile.Close(); err != nil {
		return err
	}

	if err = os.Rename(tempPath, cacheFilePath); err != nil {
		return err
	}

	metadata := proxiedImageMetadata{
		ContentType: strings.TrimSpace(resp.Header.Get("Content-Type")),
	}
	metadataBytes, err := json.Marshal(metadata)
	if err != nil {
		return nil
	}
	if err = os.WriteFile(metadataFilePath, metadataBytes, 0o644); err != nil {
		return nil
	}
	return nil
}

func streamProxyResponseAndPersistCache(ctx *fiber.Ctx, resp *http.Response, cacheFilePath string, metadataFilePath string, rawURL string) error {
	tempFile, err := os.CreateTemp(filepath.Dir(cacheFilePath), "pixiv-proxy-*.tmp")
	if err != nil {
		log.Warn().Err(err).Str("url", rawURL).Msg("Failed to create image proxy cache temp file; streaming without cache")
		return ctx.Status(fiber.StatusOK).SendStream(closeAfterRead{ReadCloser: resp.Body})
	}

	tempPath := tempFile.Name()
	pipeReader, pipeWriter := io.Pipe()
	startedAt := time.Now()

	go func() {
		defer func() {
			_ = resp.Body.Close()
		}()

		bytesWritten, copyErr := io.Copy(io.MultiWriter(tempFile, pipeWriter), resp.Body)
		closeErr := tempFile.Close()
		if copyErr != nil {
			_ = pipeWriter.CloseWithError(copyErr)
			_ = os.Remove(tempPath)
			log.Warn().
				Err(copyErr).
				Str("url", rawURL).
				Dur("duration", time.Since(startedAt)).
				Msg("Failed while streaming proxied Pixiv image")
			return
		}
		if closeErr != nil {
			_ = pipeWriter.Close()
			_ = os.Remove(tempPath)
			log.Warn().Err(closeErr).Str("url", rawURL).Msg("Failed to close image proxy cache temp file")
			return
		}
		if err := os.Rename(tempPath, cacheFilePath); err != nil {
			_ = os.Remove(tempPath)
			log.Warn().Err(err).Str("url", rawURL).Msg("Failed to promote image proxy cache file")
		} else {
			writeProxyMetadata(metadataFilePath, resp.Header.Get("Content-Type"))
			log.Debug().
				Str("url", rawURL).
				Int64("bytes", bytesWritten).
				Dur("duration", time.Since(startedAt)).
				Msg("Streamed and cached proxied Pixiv image")
		}
		_ = pipeWriter.Close()
	}()

	err = ctx.Status(fiber.StatusOK).SendStream(pipeReader)
	if err != nil {
		_ = pipeReader.CloseWithError(err)
	}
	return err
}

type closeAfterRead struct {
	io.ReadCloser
}

func (reader closeAfterRead) Read(p []byte) (int, error) {
	n, err := reader.ReadCloser.Read(p)
	if err != nil {
		_ = reader.ReadCloser.Close()
	}
	return n, err
}

func writeProxyMetadata(metadataFilePath string, contentType string) {
	metadata := proxiedImageMetadata{
		ContentType: strings.TrimSpace(contentType),
	}
	metadataBytes, err := json.Marshal(metadata)
	if err != nil {
		return
	}
	_ = os.WriteFile(metadataFilePath, metadataBytes, 0o644)
}

func serveCachedProxyFile(ctx *fiber.Ctx, cacheFilePath string, metadataFilePath string) error {
	file, err := os.Open(cacheFilePath)
	if err != nil {
		return err
	}

	fileInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}

	contentType := readCachedContentType(metadataFilePath)
	if contentType == "" {
		headerBytes := make([]byte, 512)
		readCount, readErr := file.Read(headerBytes)
		if readErr != nil && readErr != io.EOF {
			_ = file.Close()
			return readErr
		}
		contentType = http.DetectContentType(headerBytes[:readCount])
		if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
			_ = file.Close()
			return seekErr
		}
	}

	if contentType != "" {
		ctx.Set("Content-Type", contentType)
	}
	ctx.Set("Content-Length", fmt.Sprintf("%d", fileInfo.Size()))
	ctx.Set("Cache-Control", imageProxyCacheControl)
	ctx.Set("Content-Disposition", "inline")
	return ctx.Status(fiber.StatusOK).SendStream(file)
}

func readCachedContentType(metadataFilePath string) string {
	metadataBytes, err := os.ReadFile(metadataFilePath)
	if err != nil || len(metadataBytes) == 0 {
		return ""
	}

	var metadata proxiedImageMetadata
	if err = json.Unmarshal(metadataBytes, &metadata); err != nil {
		return ""
	}
	return strings.TrimSpace(metadata.ContentType)
}
