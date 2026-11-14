package media

/*
#cgo pkg-config: libavformat libavcodec libavutil
#include <libavformat/avformat.h>
static int seg_audio_stream(AVFormatContext *f) {
    return av_find_best_stream(f, AVMEDIA_TYPE_AUDIO, -1, -1, NULL, 0);
}
static AVStream *seg_stream(AVFormatContext *f, int i) { return f->streams[i]; }
static int seg_copy_par(AVCodecParameters *dst, AVCodecParameters *src) {
    return avcodec_parameters_copy(dst, src);
}
static int64_t seg_rescale(int64_t ms, AVRational tb) {
    return av_rescale_q(ms, (AVRational){1, 1000}, tb);
}
static int64_t seg_nopts(void) { return AV_NOPTS_VALUE; }
static int64_t seg_pts(AVPacket *p) { return p->pts; }
static int64_t seg_dts(AVPacket *p) { return p->dts; }
static int64_t seg_duration(AVPacket *p) { return p->duration; }
static void seg_set_ts(AVPacket *p, int64_t pts, int64_t dts) { p->pts = pts; p->dts = dts; p->pos = -1; }
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

// RemuxSegment stream-copies the audio packets overlapping [startMs, endMs)
// into outPath with timestamps rebased to zero. ASR uses it to hand one
// audio/mp4 segment to the inference service (DESIGN_v2 6.3 seg_{idx}.m4s).
func RemuxSegment(inPath, outPath string, startMs, endMs int64) error {
	return remuxAudioRange(inPath, outPath, startMs, endMs, true)
}

func remuxAudioRange(inPath, outPath string, startMs, endMs int64, windowed bool) error {
	cin := C.CString(inPath)
	defer C.free(unsafe.Pointer(cin))
	cout := C.CString(outPath)
	defer C.free(unsafe.Pointer(cout))

	var in *C.AVFormatContext
	if rc := C.avformat_open_input(&in, cin, nil, nil); rc < 0 {
		return fmt.Errorf("open: %s", avErr(int(rc)))
	}
	defer C.avformat_close_input(&in)
	if rc := C.avformat_find_stream_info(in, nil); rc < 0 {
		return fmt.Errorf("stream info: %s", avErr(int(rc)))
	}
	idx := C.seg_audio_stream(in)
	if idx < 0 {
		return ErrNoAudio
	}
	ist := C.seg_stream(in, idx)
	var startTS, endTS C.int64_t
	if windowed {
		startTS = C.seg_rescale(C.int64_t(startMs), ist.time_base)
		endTS = C.seg_rescale(C.int64_t(endMs), ist.time_base)
		if startTS > 0 {
			if rc := C.av_seek_frame(in, idx, startTS, C.AVSEEK_FLAG_BACKWARD); rc < 0 {
				return fmt.Errorf("seek: %s", avErr(int(rc)))
			}
		}
	}

	var out *C.AVFormatContext
	if rc := C.avformat_alloc_output_context2(&out, nil, nil, cout); rc < 0 || out == nil {
		cfmt := C.CString("matroska")
		rc = C.avformat_alloc_output_context2(&out, nil, cfmt, cout)
		C.free(unsafe.Pointer(cfmt))
		if rc < 0 || out == nil {
			return fmt.Errorf("output context: %s", avErr(int(rc)))
		}
	}
	defer C.avformat_free_context(out)

	ost := C.avformat_new_stream(out, nil)
	if ost == nil {
		return errors.New("new stream")
	}
	if rc := C.seg_copy_par(ost.codecpar, ist.codecpar); rc < 0 {
		return fmt.Errorf("copy params: %s", avErr(int(rc)))
	}
	ost.codecpar.codec_tag = 0
	ost.time_base = ist.time_base

	if out.oformat.flags&C.AVFMT_NOFILE == 0 {
		if rc := C.avio_open(&out.pb, cout, C.AVIO_FLAG_WRITE); rc < 0 {
			return fmt.Errorf("open output: %s", avErr(int(rc)))
		}
		defer C.avio_closep(&out.pb)
	}
	if rc := C.avformat_write_header(out, nil); rc < 0 {
		return fmt.Errorf("write header: %s", avErr(int(rc)))
	}

	pkt := C.av_packet_alloc()
	if pkt == nil {
		return errors.New("alloc packet")
	}
	defer C.av_packet_free(&pkt)

	nopts := C.seg_nopts()
	written := 0
	for {
		if rc := C.av_read_frame(in, pkt); rc < 0 {
			break
		}
		if pkt.stream_index != idx {
			C.av_packet_unref(pkt)
			continue
		}
		if windowed {
			ts := C.seg_pts(pkt)
			if ts == nopts {
				ts = C.seg_dts(pkt)
			}
			dur := C.seg_duration(pkt)
			if ts != nopts && endTS > startTS && ts >= endTS {
				C.av_packet_unref(pkt)
				break
			}
			if ts != nopts && dur > 0 && ts+dur <= startTS {
				C.av_packet_unref(pkt)
				continue
			}
		}
		C.av_packet_rescale_ts(pkt, ist.time_base, ost.time_base)
		if windowed && startTS > 0 {
			pts := C.seg_pts(pkt)
			dts := C.seg_dts(pkt)
			if pts != nopts {
				pts -= startTS
				if pts < 0 {
					pts = 0
				}
			}
			if dts != nopts {
				dts -= startTS
				if dts < 0 {
					dts = 0
				}
			}
			C.seg_set_ts(pkt, pts, dts)
		} else {
			pkt.pos = -1
		}
		pkt.stream_index = ost.index
		if rc := C.av_interleaved_write_frame(out, pkt); rc < 0 {
			C.av_packet_unref(pkt)
			return fmt.Errorf("write frame: %s", avErr(int(rc)))
		}
		written++
		C.av_packet_unref(pkt)
	}
	if windowed && written == 0 {
		return ErrNoAudio
	}
	if rc := C.av_write_trailer(out); rc < 0 {
		return fmt.Errorf("write trailer: %s", avErr(int(rc)))
	}
	return nil
}
