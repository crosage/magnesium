package database

import (
	"go_/structs"
)

func GetPageByPid(ownerUserID int, pid int) ([]structs.Page, error) {
	var pages []structs.Page
	rows, err := db.Query(`
		SELECT p.id,p.image_id,p.page_id
		FROM page p 
		INNER JOIN image i ON p.image_id=i.pid
		WHERE p.owner_user_id = ? AND i.owner_user_id = ? AND i.pid=?
		ORDER BY p.page_id ASC
	`, ownerUserID, ownerUserID, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var page structs.Page
		if err := rows.Scan(&page.ID, &page.ImageID, &page.PageID); err != nil {
			return nil, err
		}
		pages = append(pages, page)
	}
	return pages, nil
}

func GetPageByPidCurrent(pid int) ([]structs.Page, error) {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return nil, err
	}
	return GetPageByPid(ownerUserID, pid)
}

func GetPagesByPids(ownerUserID int, pids []int) (map[int][]structs.Page, error) {
	pagesByPid := make(map[int][]structs.Page)
	pids = uniqueInts(pids)
	if len(pids) == 0 {
		return pagesByPid, nil
	}

	args := make([]interface{}, 0, len(pids))
	for _, pid := range pids {
		args = append(args, pid)
	}

	rows, err := db.Query(`
		SELECT p.id,p.image_id,p.page_id
		FROM page p
		WHERE p.owner_user_id = ? AND p.image_id IN (`+buildPlaceholders(len(pids))+`)
		ORDER BY p.image_id,p.page_id ASC
	`, append([]interface{}{ownerUserID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var page structs.Page
		if err := rows.Scan(&page.ID, &page.ImageID, &page.PageID); err != nil {
			return nil, err
		}
		pagesByPid[page.ImageID] = append(pagesByPid[page.ImageID], page)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pagesByPid, nil
}

func GetPagesByPidsCurrent(pids []int) (map[int][]structs.Page, error) {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return nil, err
	}
	return GetPagesByPids(ownerUserID, pids)
}

func ReplacePagesByPid(ownerUserID int, pid int, pageCount int) error {
	if pageCount <= 0 {
		pageCount = 1
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if _, err = tx.Exec("DELETE FROM page WHERE owner_user_id = ? AND image_id = ?", ownerUserID, pid); err != nil {
		return err
	}

	for pageID := 0; pageID < pageCount; pageID++ {
		if _, err = tx.Exec(
			"INSERT INTO page (owner_user_id, image_id, page_id) VALUES (?, ?, ?)",
			ownerUserID,
			pid,
			pageID,
		); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func ReplacePagesByPidCurrent(pid int, pageCount int) error {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return err
	}
	return ReplacePagesByPid(ownerUserID, pid, pageCount)
}

func UpdatePage(id, newPageNum int) error {
	_, err := db.Exec("UPDATE page SET page_num = ? WHERE id = ?", newPageNum, id)
	return err
}

func DeletePage(id int) error {
	_, err := db.Exec("DELETE FROM page WHERE id = ?", id)
	return err
}
