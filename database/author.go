package database

import (
	"database/sql"
	"go_/structs"
	"time"
)

const authorAvatarRefreshInterval = 14 * 24 * time.Hour

func currentOwnerUserID() (int, error) {
	user, err := EnsureActiveAppUser()
	if err != nil {
		return 0, err
	}
	return user.ID, nil
}

func CreateAuthor(author structs.Author) (int, error) {
	result, err := db.Exec(
		"INSERT INTO author (name, uid, avatar_url, avatar_updated_at) VALUES (?, ?, ?, ?)",
		author.Name,
		author.UID,
		author.AvatarURL,
		author.AvatarUpdatedAt,
	)
	if err != nil {
		return 0, err
	}

	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}

	return int(id), nil
}

func GetAuthorByNameCurrent(name string) (structs.Author, error) {
	return GetAuthorByName(name)
}

func GetAuthorByName(name string) (structs.Author, error) {
	var author structs.Author
	row := db.QueryRow(
		"SELECT id, name, uid, COALESCE(avatar_url, ''), COALESCE(avatar_updated_at, 0) FROM author WHERE name = ?",
		name,
	)
	err := scanAuthorRow(row, &author)
	if err != nil {
		if err == sql.ErrNoRows {
			return author, sql.ErrNoRows
		}
		return author, err
	}
	return author, nil
}

func GetAuthorByUIDCurrent(uid string) (structs.Author, error) {
	return GetAuthorByUID(uid)
}

func GetAuthorByUID(uid string) (structs.Author, error) {
	var author structs.Author
	row := db.QueryRow(
		"SELECT id, name, uid, COALESCE(avatar_url, ''), COALESCE(avatar_updated_at, 0) FROM author WHERE uid = ?",
		uid,
	)
	err := scanAuthorRow(row, &author)
	if err != nil {
		if err == sql.ErrNoRows {
			return author, sql.ErrNoRows
		}
		return author, err
	}
	return author, nil
}

func GetAuthorByIdCurrent(id int) (structs.Author, error) {
	return GetAuthorById(id)
}

func GetAuthorById(id int) (structs.Author, error) {
	var author structs.Author
	row := db.QueryRow(
		"SELECT id, name, uid, COALESCE(avatar_url, ''), COALESCE(avatar_updated_at, 0) FROM author WHERE id = ?",
		id,
	)
	err := scanAuthorRow(row, &author)
	if err != nil {
		if err == sql.ErrNoRows {
			return author, sql.ErrNoRows
		}
		return author, err
	}
	return author, nil
}

func GetAuthorsByIdsCurrent(ids []int) (map[int]structs.Author, error) {
	return GetAuthorsByIds(ids)
}

func GetAuthorsByIds(ids []int) (map[int]structs.Author, error) {
	authors := make(map[int]structs.Author)
	ids = uniqueInts(ids)
	if len(ids) == 0 {
		return authors, nil
	}

	args := make([]interface{}, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}

	rows, err := db.Query(
		"SELECT id, name, uid, COALESCE(avatar_url, ''), COALESCE(avatar_updated_at, 0) FROM author WHERE id IN ("+buildPlaceholders(len(ids))+")",
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var author structs.Author
		if err := scanAuthorRow(rows, &author); err != nil {
			return nil, err
		}
		authors[author.ID] = author
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return authors, nil
}

func GetOrCreateAuthorCurrent(author structs.Author) (structs.Author, error) {
	return GetOrCreateAuthor(author)
}

func GetOrCreateAuthor(author structs.Author) (structs.Author, error) {
	if author.UID != "" {
		existingAuthor, err := GetAuthorByUID(author.UID)
		if err == nil {
			if existingAuthor.Name != author.Name && author.Name != "" {
				_, updateErr := db.Exec("UPDATE author SET name = ? WHERE id = ?", author.Name, existingAuthor.ID)
				if updateErr == nil {
					existingAuthor.Name = author.Name
				}
			}
			return existingAuthor, nil
		}
		if err != sql.ErrNoRows {
			return structs.Author{}, err
		}
	}

	existingAuthor, err := GetAuthorByName(author.Name)
	if err == nil {
		if existingAuthor.UID == "" && author.UID != "" {
			_, updateErr := db.Exec("UPDATE author SET uid = ? WHERE id = ?", author.UID, existingAuthor.ID)
			if updateErr == nil {
				existingAuthor.UID = author.UID
			}
		}
		return existingAuthor, nil
	} else if err == sql.ErrNoRows {
		newAuthor := structs.Author{
			Name:            author.Name,
			UID:             author.UID,
			AvatarURL:       author.AvatarURL,
			AvatarUpdatedAt: author.AvatarUpdatedAt,
		}
		id, createErr := CreateAuthor(newAuthor)
		newAuthor.ID = id
		if createErr != nil {
			return structs.Author{}, createErr
		}
		newAuthor.AvatarNeedsFresh = shouldRefreshAuthorAvatar(newAuthor.AvatarUpdatedAt)
		return newAuthor, nil
	} else {
		return structs.Author{}, err
	}
}

func UpdateAuthorAvatarByUIDCurrent(uid string, avatarURL string, updatedAt int64) error {
	return UpdateAuthorAvatarByUID(uid, avatarURL, updatedAt)
}

func UpdateAuthorAvatarByUID(uid string, avatarURL string, updatedAt int64) error {
	if updatedAt <= 0 {
		updatedAt = time.Now().Unix()
	}
	_, err := db.Exec(
		"UPDATE author SET avatar_url = ?, avatar_updated_at = ? WHERE uid = ?",
		avatarURL,
		updatedAt,
		uid,
	)
	return err
}

func scanAuthorRow(scanner interface {
	Scan(dest ...interface{}) error
}, author *structs.Author) error {
	err := scanner.Scan(
		&author.ID,
		&author.Name,
		&author.UID,
		&author.AvatarURL,
		&author.AvatarUpdatedAt,
	)
	if err != nil {
		return err
	}
	author.AvatarNeedsFresh = shouldRefreshAuthorAvatar(author.AvatarUpdatedAt) || author.AvatarURL == ""
	return nil
}

func shouldRefreshAuthorAvatar(updatedAt int64) bool {
	if updatedAt <= 0 {
		return true
	}
	return time.Since(time.Unix(updatedAt, 0)) > authorAvatarRefreshInterval
}
