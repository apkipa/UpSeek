package media

import "errors"

// ErrNoAudio reports a container without an audio track, which the pipeline
// treats as an empty subtitle track rather than a failure.
var ErrNoAudio = errors.New("no audio stream")

// RemuxAudio stream-copies the first audio track into outPath without decoding
// it. ASR uses this to demux uploaded containers into upseek-tmp before
// segmenting/transcribing (§3.3). Containers without audio return ErrNoAudio.
func RemuxAudio(inPath, outPath string) error {
	return remuxAudioRange(inPath, outPath, 0, 0, false)
}
