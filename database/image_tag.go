package database

import "go_/structs"

func InsertImageTag(ownerUserID int, pid int, tagId int) error {
	_, err := db.Exec("INSERT INTO image_tag(owner_user_id,image_id,tag_id) VALUES(?,?,?) ", ownerUserID, pid, tagId)
	if err != nil {
		return err
	}
	return nil
}

func InsertImageTagCurrent(pid int, tagId int) error {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return err
	}
	return InsertImageTag(ownerUserID, pid, tagId)
}

func GetTagsByPid(ownerUserID int, pid int) ([]structs.Tag, error) {
	var tags []structs.Tag
	rows, err := db.Query(`
		SELECT t.id,t.name,t.translate_name
		FROM tag t
		INNER JOIN image_tag it ON t.id=it.tag_id
		WHERE t.owner_user_id = ? AND it.owner_user_id = ? AND it.image_id=?
	`, ownerUserID, ownerUserID, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tag structs.Tag
		if err := rows.Scan(&tag.ID, &tag.Name, &tag.TranslateName); err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	return tags, nil
}

func GetTagsByPidCurrent(pid int) ([]structs.Tag, error) {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return nil, err
	}
	return GetTagsByPid(ownerUserID, pid)
}

func GetTagsByPids(ownerUserID int, pids []int) (map[int][]structs.Tag, error) {
	tagsByPid := make(map[int][]structs.Tag)
	pids = uniqueInts(pids)
	if len(pids) == 0 {
		return tagsByPid, nil
	}

	args := make([]interface{}, 0, len(pids))
	for _, pid := range pids {
		args = append(args, pid)
	}

	rows, err := db.Query(`
		SELECT it.image_id,t.id,t.name,t.translate_name
		FROM tag t
		INNER JOIN image_tag it ON t.id=it.tag_id
		WHERE t.owner_user_id = ? AND it.owner_user_id = ? AND it.image_id IN (`+buildPlaceholders(len(pids))+`)
		ORDER BY it.image_id,t.id
	`, append([]interface{}{ownerUserID, ownerUserID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var pid int
		var tag structs.Tag
		if err := rows.Scan(&pid, &tag.ID, &tag.Name, &tag.TranslateName); err != nil {
			return nil, err
		}
		tagsByPid[pid] = append(tagsByPid[pid], tag)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tagsByPid, nil
}

func GetTagsByPidsCurrent(pids []int) (map[int][]structs.Tag, error) {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return nil, err
	}
	return GetTagsByPids(ownerUserID, pids)
}
