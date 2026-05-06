package structs

type AppUser struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	PixivUserID string `json:"pixiv_user_id"`
	IsActive    bool   `json:"is_active"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}
