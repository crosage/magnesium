package handlers

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

var imageCacheRoot = getEnv("PIXIV_HELPER_CACHE_DIR", `D:\PixivHelperCache`)

var (
	backgroundIllustImportRunning int64
	authorProfileSyncRunning      int64
	maintenanceJobRunning         int64

	recentFailureTracker = struct {
		mu         sync.Mutex
		timestamps []time.Time
	}{}
)

func beginBackgroundIllustImportTask() func() {
	atomic.AddInt64(&backgroundIllustImportRunning, 1)
	return func() {
		atomic.AddInt64(&backgroundIllustImportRunning, -1)
	}
}

func beginAuthorProfileSyncTask() func() {
	atomic.AddInt64(&authorProfileSyncRunning, 1)
	return func() {
		atomic.AddInt64(&authorProfileSyncRunning, -1)
	}
}

func beginMaintenanceJobTask() func() {
	atomic.AddInt64(&maintenanceJobRunning, 1)
	return func() {
		atomic.AddInt64(&maintenanceJobRunning, -1)
	}
}

func recordRecentFailure() {
	recentFailureTracker.mu.Lock()
	defer recentFailureTracker.mu.Unlock()

	now := time.Now()
	recentFailureTracker.timestamps = append(recentFailureTracker.timestamps, now)
	recentFailureTracker.timestamps = pruneFailureTimestampsLocked(
		recentFailureTracker.timestamps,
		now.Add(-24*time.Hour),
	)
}

func recentFailureCount(window time.Duration) int {
	recentFailureTracker.mu.Lock()
	defer recentFailureTracker.mu.Unlock()

	cutoff := time.Now().Add(-window)
	recentFailureTracker.timestamps = pruneFailureTimestampsLocked(
		recentFailureTracker.timestamps,
		cutoff,
	)
	return len(recentFailureTracker.timestamps)
}

func pruneFailureTimestampsLocked(timestamps []time.Time, cutoff time.Time) []time.Time {
	if len(timestamps) == 0 {
		return timestamps
	}

	firstValid := 0
	for firstValid < len(timestamps) && timestamps[firstValid].Before(cutoff) {
		firstValid++
	}
	if firstValid == 0 {
		return timestamps
	}
	if firstValid >= len(timestamps) {
		return nil
	}
	return append([]time.Time(nil), timestamps[firstValid:]...)
}

func currentRunningTaskCount() int64 {
	return atomic.LoadInt64(&backgroundIllustImportRunning) +
		atomic.LoadInt64(&authorProfileSyncRunning) +
		atomic.LoadInt64(&maintenanceJobRunning)
}

func collectImageCacheSummary(rootPath string) (int64, int, error) {
	if rootPath == "" {
		rootPath = imageCacheRoot
	}

	info, err := os.Stat(rootPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	if !info.IsDir() {
		return info.Size(), 1, nil
	}

	var totalBytes int64
	fileCount := 0

	err = filepath.Walk(rootPath, func(path string, fileInfo os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if fileInfo == nil || fileInfo.IsDir() {
			return nil
		}
		totalBytes += fileInfo.Size()
		fileCount++
		return nil
	})
	if err != nil {
		return 0, 0, err
	}

	return totalBytes, fileCount, nil
}
