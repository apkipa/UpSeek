package db

// VideoJoin is the FROM/JOIN skeleton shared by every read of video_item that
// also needs the creator row. Callers keep their own column lists, because each
// one needs a different slice of the table; the join condition is the part that
// must not be copy-pasted, or a schema change would have to be found in five
// files.
const VideoJoin = " FROM video_item v JOIN creator c ON c.id = v.creator_id"

// VideoJoinLeft keeps videos whose creator row is missing. The list endpoints use
// it so a half-ingested row still shows up; search paths use VideoJoin because a
// result there always needs a creator name.
const VideoJoinLeft = " FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id"

// LatestTaskStatusExpr resolves the single representative task status for row v,
// prioritizing active/failed/cancelled states across each task_type's newest row.
const LatestTaskStatusExpr = `COALESCE((SELECT t.status FROM video_task t
		WHERE t.video_item_id = v.id
		  AND t.id = (SELECT MAX(t2.id) FROM video_task t2 WHERE t2.video_item_id = t.video_item_id AND t2.task_type = t.task_type)
		ORDER BY FIELD(t.status, 'RUNNING', 'PENDING', 'WAITING', 'FAILED', 'CANCELLED', 'DONE'), t.id DESC LIMIT 1), '')`
