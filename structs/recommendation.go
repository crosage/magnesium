package structs

type RecommendationImage struct {
	PID           int      `json:"pid"`
	Title         string   `json:"title"`
	Author        Author   `json:"author"`
	ThumbURL      string   `json:"thumb_url"`
	BookmarkCount int      `json:"bookmark_count"`
	IsBookmarked  bool     `json:"is_bookmarked"`
	PageCount     int      `json:"page_count"`
	Width         int      `json:"width"`
	Height        int      `json:"height"`
	PublishedAt   int64    `json:"published_at"`
	Tags          []string `json:"tags"`
	Type          string   `json:"type"`
}

type DailyRankingImage struct {
	PID           int      `json:"pid"`
	Title         string   `json:"title"`
	Author        Author   `json:"author"`
	ThumbURL      string   `json:"thumb_url"`
	BookmarkCount int      `json:"bookmark_count"`
	PageCount     int      `json:"page_count"`
	Width         int      `json:"width"`
	Height        int      `json:"height"`
	PublishedAt   int64    `json:"published_at"`
	Tags          []string `json:"tags"`
	Type          string   `json:"type"`
	Rank          int      `json:"rank"`
	PreviousRank  int      `json:"previous_rank"`
	ViewCount     int      `json:"view_count"`
	DateLabel     string   `json:"date_label"`
}
