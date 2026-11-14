package media

import "errors"

// ErrNoAudio reports a container without an audio track, which the pipeline
// treats as an empty subtitle track rather than a failure.
var ErrNoAudio = errors.New("no audio stream")

// RemuxAudio stream-copies the first audio track into outPath without decoding
// it. The MEDIA upload_prep stage uses this to demux uploaded containers into
// a standalone audio track before CAS promotion. Containers without audio
// return ErrNoAudio.
func RemuxAudio(inPath, outPath string) error {
	return remuxAudioRange(inPath, outPath, 0, 0, false)
}
