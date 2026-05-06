package database

import (
	"database/sql"
	_ "github.com/mattn/go-sqlite3"
	"github.com/rs/zerolog/log"
)

func GetPixivCookie() (string, error) {
	user, err := EnsureActiveAppUser()
	if err != nil {
		return "", err
	}
	return GetPixivCookieByUserID(user.ID)
}

func GetPixivCookieByUserID(userID int) (string, error) {
	return GetUserConfiguration(userID, userConfigPixivCookie)
}

func UpdatePixivCookie(newCookie string) error {
	user, err := EnsureActiveAppUser()
	if err != nil {
		return err
	}
	return UpdatePixivCookieByUserID(user.ID, newCookie)
}

func UpdatePixivCookieByUserID(userID int, newCookie string) error {
	err := SetUserConfiguration(userID, userConfigPixivCookie, newCookie)
	if err != nil {
		log.Error().Err(err).Msg("鏇存柊鏁版嵁搴撲腑鐨?Pixiv Cookie 澶辫触")
		return err
	}
	log.Info().Int("user_id", userID).Msg("鏁版嵁搴撲腑鐨?Pixiv Cookie 宸叉洿鏂?")
	return nil
}

func GetLegacyPixivCookie() (string, error) {
	var cookie sql.NullString
	err := db.QueryRow("SELECT value FROM configuration WHERE key = 'pixiv_cookie'").Scan(&cookie)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", nil
		}
		return "", err
	}
	return cookie.String, nil
}
