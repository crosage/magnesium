package database

import "time"

type SystemSummaryRow struct {
	ImageTotal      int
	AuthorTotal     int
	BookmarkedTotal int
	Recent24hAdded  int
}

func GetSystemSummaryRow(ownerUserID int) (SystemSummaryRow, error) {
	var row SystemSummaryRow
	recentCutoff := time.Now().Add(-24 * time.Hour).Unix()

	err := db.QueryRow(`
		SELECT
			(SELECT COUNT(*) FROM image) AS image_total,
			(SELECT COUNT(*) FROM author) AS author_total,
			(SELECT COUNT(*) FROM image_user_state WHERE user_id = ? AND is_bookmarked = 1) AS bookmarked_total,
			(
				SELECT COUNT(*)
				FROM image
				WHERE COALESCE(NULLIF(CAST(published_at AS INTEGER), 0), CAST(updated_at AS INTEGER), 0) >= ?
			) AS recent_24h_added
	`, ownerUserID, recentCutoff).Scan(
		&row.ImageTotal,
		&row.AuthorTotal,
		&row.BookmarkedTotal,
		&row.Recent24hAdded,
	)
	return row, err
}

func GetSystemSummaryRowCurrent() (SystemSummaryRow, error) {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return SystemSummaryRow{}, err
	}
	return GetSystemSummaryRow(ownerUserID)
}
