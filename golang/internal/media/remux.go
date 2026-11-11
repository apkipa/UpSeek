package media

/*
#cgo pkg-config: libavformat libavcodec libavutil
#include <libavformat/avformat.h>
#include <libavutil/error.h>

static void rm_err_text(int code, char *buf, int n) { av_strerror(code, buf, n); }
static int rm_audio_stream(AVFormatContext *f) {
    return av_find_best_stream(f, AVMEDIA_TYPE_AUDIO, -1, -1, NULL, 0);
}
static AVStream *rm_stream(AVFormatContext *f, int i) { return f->streams[i]; }
static int rm_copy_par(AVCodecParameters *dst, AVCodecParameters *src) {
    return avcodec_parameters_copy(dst, src);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

// ErrNoAudio reports a container without an audio track, which the pipeline
// treats as an empty subtitle track rather than a failure.
var ErrNoAudio = errors.New("no audio stream")

// RemuxAudio stream-copies the first audio track into outPath without decoding
// it. FRAMES uses this to publish the permanent audio.m4s for uploaded files so
// ASR never has to pull the whole video. Containers without audio return
// ErrNoAudio.
func RemuxAudio(inPath, outPath string) error {
	cin := C.CString(inPath)
	defer C.free(unsafe.Pointer(cin))
	cout := C.CString(outPath)
	defer C.free(unsafe.Pointer(cout))

	var in *C.AVFormatContext
	if rc := C.avformat_open_input(&in, cin, nil, nil); rc < 0 {
		return fmt.Errorf("open: %s", rmErr(rc))
	}
	defer C.avformat_close_input(&in)
	if rc := C.avformat_find_stream_info(in, nil); rc < 0 {
		return fmt.Errorf("stream info: %s", rmErr(rc))
	}
	idx := C.rm_audio_stream(in)
	if idx < 0 {
		return ErrNoAudio
	}
	ist := C.rm_stream(in, idx)

	var out *C.AVFormatContext
	if rc := C.avformat_alloc_output_context2(&out, nil, nil, cout); rc < 0 || out == nil {
		return fmt.Errorf("output context: %s", rmErr(rc))
	}
	defer C.avformat_free_context(out)

	ost := C.avformat_new_stream(out, nil)
	if ost == nil {
		return errors.New("new stream")
	}
	if rc := C.rm_copy_par(ost.codecpar, ist.codecpar); rc < 0 {
		return fmt.Errorf("copy params: %s", rmErr(rc))
	}
	ost.codecpar.codec_tag = 0
	ost.time_base = ist.time_base

	if out.oformat.flags&C.AVFMT_NOFILE == 0 {
		if rc := C.avio_open(&out.pb, cout, C.AVIO_FLAG_WRITE); rc < 0 {
			return fmt.Errorf("open output: %s", rmErr(rc))
		}
		defer C.avio_closep(&out.pb)
	}
	if rc := C.avformat_write_header(out, nil); rc < 0 {
		return fmt.Errorf("write header: %s", rmErr(rc))
	}

	pkt := C.av_packet_alloc()
	if pkt == nil {
		return errors.New("alloc packet")
	}
	defer C.av_packet_free(&pkt)

	for {
		if rc := C.av_read_frame(in, pkt); rc < 0 {
			break
		}
		if pkt.stream_index == idx {
			C.av_packet_rescale_ts(pkt, ist.time_base, ost.time_base)
			pkt.stream_index = ost.index
			pkt.pos = -1
			if rc := C.av_interleaved_write_frame(out, pkt); rc < 0 {
				C.av_packet_unref(pkt)
				return fmt.Errorf("write frame: %s", rmErr(rc))
			}
		}
		C.av_packet_unref(pkt)
	}
	if rc := C.av_write_trailer(out); rc < 0 {
		return fmt.Errorf("write trailer: %s", rmErr(rc))
	}
	return nil
}

func rmErr(code C.int) string {
	buf := make([]byte, 256)
	C.rm_err_text(code, (*C.char)(unsafe.Pointer(&buf[0])), C.int(len(buf)))
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	return string(buf[:n])
}
