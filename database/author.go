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
		"INSERT INTO author (owner_user_id, name, uid, avatar_url, avatar_updated_at) VALUES (?, ?, ?, ?, ?)",
		author.ID,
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
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return structs.Author{}, err
	}
	return GetAuthorByName(ownerUserID, name)
}

func GetAuthorByName(ownerUserID int, name string) (structs.Author, error) {
	var author structs.Author
	row := db.QueryRow(
		"SELECT id, name, uid, COALESCE(avatar_url, ''), COALESCE(avatar_updated_at, 0) FROM author WHERE owner_user_id = ? AND name = ?",
		ownerUserID,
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
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return structs.Author{}, err
	}
	return GetAuthorByUID(ownerUserID, uid)
}

func GetAuthorByUID(ownerUserID int, uid string) (structs.Author, error) {
	var author structs.Author
	row := db.QueryRow(
		"SELECT id, name, uid, COALESCE(avatar_url, ''), COALESCE(avatar_updated_at, 0) FROM author WHERE owner_user_id = ? AND uid = ?",
		ownerUserID,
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
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return structs.Author{}, err
	}
	return GetAuthorById(ownerUserID, id)
}

func GetAuthorById(ownerUserID int, id int) (structs.Author, error) {
	var author structs.Author
	row := db.QueryRow(
		"SELECT id, name, uid, COALESCE(avatar_url, ''), COALESCE(avatar_updated_at, 0) FROM author WHERE owner_user_id = ? AND id = ?",
		ownerUserID,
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
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return nil, err
	}
	return GetAuthorsByIds(ownerUserID, ids)
}

func GetAuthorsByIds(ownerUserID int, ids []int) (map[int]structs.Author, error) {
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
		"SELECT id, name, uid, COALESCE(avatar_url, ''), COALESCE(avatar_updated_at, 0) FROM author WHERE owner_user_id = ? AND id IN ("+buildPlaceholders(len(ids))+")",
		append([]interface{}{ownerUserID}, args...)...,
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
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return structs.Author{}, err
	}
	return GetOrCreateAuthor(ownerUserID, author)
}

func GetOrCreateAuthor(ownerUserID int, author structs.Author) (structs.Author, error) {
	if author.UID != "" {
		existingAuthor, err := GetAuthorByUID(ownerUserID, author.UID)
		if err == nil {
			if existingAuthor.Name != author.Name && author.Name != "" {
				_, updateErr := db.Exec("UPDATE author SET name = ? WHERE owner_user_id = ? AND id = ?", author.Name, ownerUserID, existingAuthor.ID)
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

	existingAuthor, err := GetAuthorByName(ownerUserID, author.Name)
	if err == nil {
		if existingAuthor.UID == "" && author.UID != "" {
			_, updateErr := db.Exec("UPDATE author SET uid = ? WHERE owner_user_id = ? AND id = ?", author.UID, ownerUserID, existingAuthor.ID)
			if updateErr == nil {
				existingAuthor.UID = author.UID
			}
		}
		return existingAuthor, nil
	} else if err == sql.ErrNoRows {
		newAuthor := structs.Author{
			ID:              ownerUserID,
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
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return err
	}
	return UpdateAuthorAvatarByUID(ownerUserID, uid, avatarURL, updatedAt)
}

func UpdateAuthorAvatarByUID(ownerUserID int, uid string, avatarURL string, updatedAt int64) error {
	if updatedAt <= 0 {
		updatedAt = time.Now().Unix()
	}
	_, err := db.Exec(
		"UPDATE author SET avatar_url = ?, avatar_updated_at = ? WHERE owner_user_id = ? AND uid = ?",
		avatarURL,
		updatedAt,
		ownerUserID,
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
