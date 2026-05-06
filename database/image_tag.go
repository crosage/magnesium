package database

import "go_/structs"

func InsertImageTag(pid int, tagId int) error {
	_, err := db.Exec("INSERT INTO image_tag(image_id,tag_id) VALUES(?,?) ", pid, tagId)
	if err != nil {
		return err
	}
	return nil
}

func InsertImageTagCurrent(pid int, tagId int) error {
	return InsertImageTag(pid, tagId)
}

func GetTagsByPid(pid int) ([]structs.Tag, error) {
	var tags []structs.Tag
	rows, err := db.Query(`
		SELECT t.id,t.name,t.translate_name
		FROM tag t
		INNER JOIN image_tag it ON t.id=it.tag_id
		WHERE it.image_id=?
	`, pid)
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
	return GetTagsByPid(pid)
}

func GetTagsByPids(pids []int) (map[int][]structs.Tag, error) {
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
		WHERE it.image_id IN (`+buildPlaceholders(len(pids))+`)
		ORDER BY it.image_id,t.id
	`, args...)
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
	return GetTagsByPids(pids)
}
