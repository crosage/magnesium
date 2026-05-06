package structs

type Image struct {
	ID            int       `json:"id"`
	PID           int       `json:"pid"`
	Author        Author    `json:"author"`
	Name          string    `json:"name"`
	BookmarkCount int       `json:"bookmark_count"`
	IsBookmarked  bool      `json:"is_bookmarked"`
	PublishedAt   int64     `json:"published_at"`
	UpdatedAt     int64     `json:"updated_at"`
	NeedsRefresh  bool      `json:"needs_refresh"`
	URLs          ImageURLs `json:"urls"`
	Tags          []Tag     `json:"tags"`
	Pages         []Page    `json:"pages"`
}
