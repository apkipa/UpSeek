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
