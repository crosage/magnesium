package structs

type Author struct {
	ID               int    `json:"id"`
	Name             string `json:"name"`
	UID              string `json:"uid"`
	AvatarURL        string `json:"avatar_url"`
	AvatarUpdatedAt  int64  `json:"avatar_updated_at"`
	AvatarNeedsFresh bool   `json:"avatar_needs_refresh"`
}

type AuthorCount struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	UID   string `json:"uid"`
	Count int    `json:"count"`
}

type FollowedAuthorSummary struct {
	Author              Author                      `json:"author"`
	Comment             string                      `json:"comment"`
	FollowedBack        bool                        `json:"followed_back"`
	AcceptingCommission bool                        `json:"accepting_commission"`
	Premium             bool                        `json:"premium"`
	RecentWorkPID       int                         `json:"recent_work_pid"`
	RecentWorkTitle     string                      `json:"recent_work_title"`
	RecentWorkAt        int64                       `json:"recent_work_at"`
	PixivPreviewCount   int                         `json:"pixiv_preview_count"`
	RecentWorks         []FollowedAuthorWorkPreview `json:"recent_works"`
}

type FollowedAuthorWorkPreview struct {
	PID           int    `json:"pid"`
	Title         string `json:"title"`
	ThumbURL      string `json:"thumb_url"`
	BookmarkCount int    `json:"bookmark_count"`
	PublishedAt   int64  `json:"published_at"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
}

type AuthorProfileDetails struct {
	Comment       string `json:"comment"`
	Webpage       string `json:"webpage"`
	TwitterURL    string `json:"twitter_url"`
	BackgroundURL string `json:"background_url"`
	IsFollowed    bool   `json:"is_followed"`
	Followers     int    `json:"followers"`
	Following     int    `json:"following"`
	Illusts       int    `json:"illusts"`
	Manga         int    `json:"manga"`
	Works         int    `json:"works"`
}

type AuthorSyncSummary struct {
	Checked    int  `json:"checked"`
	Existing   int  `json:"existing"`
	Queued     int  `json:"queued"`
	Imported   int  `json:"imported"`
	Failed     int  `json:"failed"`
	InProgress bool `json:"in_progress"`
}
