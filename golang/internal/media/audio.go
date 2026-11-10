package media

/*
#cgo pkg-config: libavformat libavcodec libavutil libswresample
#include <libavformat/avformat.h>
#include <libavcodec/avcodec.h>
#include <libavutil/opt.h>
#include <libavutil/channel_layout.h>
#include <libswresample/swresample.h>

static int err_eagain(void) { return AVERROR(EAGAIN); }
static int err_eof(void) { return AVERROR_EOF; }
static AVCodecParameters *stream_par(AVStream *st) { return st->codecpar; }
static const char *err_text(int code) {
    static char buf[AV_ERROR_MAX_STRING_SIZE];
    av_strerror(code, buf, sizeof(buf));
    return buf;
}
static int audio_stream_at(AVFormatContext *f) {
    return av_find_best_stream(f, AVMEDIA_TYPE_AUDIO, -1, -1, NULL, 0);
}
static AVStream *stream_at2(AVFormatContext *f, int idx) { return f->streams[idx]; }
static int frame_rate(AVFrame *fr) { return fr->sample_rate; }
static int frame_samples(AVFrame *fr) { return fr->nb_samples; }
static int frame_fmt(AVFrame *fr) { return fr->format; }
static void frame_layout(AVFrame *fr, AVChannelLayout *out) { *out = fr->ch_layout; }
static int alloc_swr(struct SwrContext **swr, AVFrame *fr) {
    AVChannelLayout in, out;
    frame_layout(fr, &in);
    av_channel_layout_default(&out, 1);
    return swr_alloc_set_opts2(swr, &out, AV_SAMPLE_FMT_S16, 16000,
                               &in, (enum AVSampleFormat)fr->format, fr->sample_rate,
                               0, NULL);
}
*/
import "C"

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"unsafe"
)

const audioSampleRate = 16000

// ErrNoAudio reports a container without an audio track, which the pipeline
// treats as an empty subtitle track rather than a failure.
var ErrNoAudio = errors.New("no audio stream")

// ExtractAudio decodes the first audio stream to 16 kHz mono PCM16 WAV. The
// inference service accepts any container, but a fixed-rate WAV lets the caller
// slice segments at exact millisecond boundaries.
func ExtractAudio(path, outPath string) (float64, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))

	var f *C.AVFormatContext
	if rc := C.avformat_open_input(&f, cpath, nil, nil); rc < 0 {
		return 0, fmt.Errorf("open: %s", C.GoString(C.err_text(rc)))
	}
	defer C.avformat_close_input(&f)
	if rc := C.avformat_find_stream_info(f, nil); rc < 0 {
		return 0, fmt.Errorf("stream info: %s", C.GoString(C.err_text(rc)))
	}

	idx := C.audio_stream_at(f)
	if idx < 0 {
		return 0, ErrNoAudio
	}
	st := C.stream_at2(f, idx)
	par := C.stream_par(st)
	dec := C.avcodec_find_decoder(par.codec_id)
	if dec == nil {
		return 0, errors.New("no audio decoder")
	}
	cc := C.avcodec_alloc_context3(dec)
	if cc == nil {
		return 0, errors.New("alloc codec context")
	}
	defer C.avcodec_free_context(&cc)
	if rc := C.avcodec_parameters_to_context(cc, par); rc < 0 {
		return 0, fmt.Errorf("params: %s", C.GoString(C.err_text(rc)))
	}
	if rc := C.avcodec_open2(cc, dec, nil); rc < 0 {
		return 0, fmt.Errorf("open codec: %s", C.GoString(C.err_text(rc)))
	}

	out, err := os.Create(outPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = out.Close() }()

	// Placeholder WAV header, patched once the data length is known.
	if _, err := out.Write(make([]byte, 44)); err != nil {
		return 0, err
	}

	frame := C.av_frame_alloc()
	defer C.av_frame_free(&frame)
	packet := C.av_packet_alloc()
	defer C.av_packet_free(&packet)

	var (
		swr     *C.struct_SwrContext
		samples int64
		pcm     []byte
	)
	defer func() {
		if swr != nil {
			C.swr_free(&swr)
		}
	}()

	// swr_convert writes through a C-owned buffer: a Go buffer here would hand
	// cgo a Go pointer reached through a Go pointer, which is rejected.
	flush := func() error {
		if swr == nil {
			return nil
		}
		for {
			chunk, n, err := swrDrain(swr, 4096)
			if err != nil {
				return fmt.Errorf("ExtractAudio: %w", err)
			}
			if n <= 0 {
				return nil
			}
			pcm = append(pcm, chunk...)
		}
	}

	for {
		rc := C.avcodec_receive_frame(cc, frame)
		if rc == 0 {
			if swr == nil {
				if C.alloc_swr(&swr, frame) < 0 || swr == nil {
					return 0, errors.New("swr init")
				}
				if C.swr_init(swr) < 0 {
					return 0, errors.New("swr init failed")
				}
			}
			chunk, n, err := swrConvert(swr, &frame.data[0], C.frame_samples(frame))
			if err != nil {
				return 0, err
			}
			if n > 0 {
				pcm = append(pcm, chunk...)
			}
			continue
		}
		if rc == C.err_eof() {
			if err := flush(); err != nil {
				return 0, err
			}
			break
		}
		if rc != C.err_eagain() {
			return 0, fmt.Errorf("decode audio: %s", C.GoString(C.err_text(rc)))
		}

		for {
			if rc := C.av_read_frame(f, packet); rc < 0 {
				C.avcodec_send_packet(cc, nil)
				break
			}
			if packet.stream_index == idx {
				C.avcodec_send_packet(cc, packet)
				C.av_packet_unref(packet)
				break
			}
			C.av_packet_unref(packet)
		}
	}

	samples = int64(len(pcm) / 2)
	if _, err := out.Write(pcm); err != nil {
		return 0, err
	}
	if err := writeWAVHeader(out, int(samples)); err != nil {
		return 0, err
	}
	return float64(samples) / audioSampleRate, nil
}

func swrConvert(swr *C.struct_SwrContext, in **C.uint8_t, inSamples C.int) ([]byte, int, error) {
	outSize := int(C.swr_get_out_samples(swr, inSamples))
	if outSize <= 0 {
		outSize = 4096
	}
	buf := C.malloc(C.size_t(outSize * 2))
	defer C.free(buf)
	outPtr := (*C.uint8_t)(buf)
	n := C.swr_convert(swr, &outPtr, C.int(outSize), in, inSamples)
	if n < 0 {
		return nil, 0, errors.New("swr convert")
	}
	return C.GoBytes(buf, C.int(n*2)), int(n), nil
}

func swrDrain(swr *C.struct_SwrContext, outSamples int) ([]byte, int, error) {
	buf := C.malloc(C.size_t(outSamples * 2))
	defer C.free(buf)
	outPtr := (*C.uint8_t)(buf)
	n := C.swr_convert(swr, &outPtr, C.int(outSamples), nil, 0)
	if n < 0 {
		return nil, 0, errors.New("swr drain")
	}
	return C.GoBytes(buf, C.int(n*2)), int(n), nil
}

func writeWAVHeader(f *os.File, samples int) error {
	dataLen := uint32(samples * 2)
	hdr := make([]byte, 44)
	copy(hdr[0:], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:], 36+dataLen)
	copy(hdr[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(hdr[16:], 16)
	binary.LittleEndian.PutUint16(hdr[20:], 1) // PCM
	binary.LittleEndian.PutUint16(hdr[22:], 1) // mono
	binary.LittleEndian.PutUint32(hdr[24:], audioSampleRate)
	binary.LittleEndian.PutUint32(hdr[28:], audioSampleRate*2)
	binary.LittleEndian.PutUint16(hdr[32:], 2)
	binary.LittleEndian.PutUint16(hdr[34:], 16)
	copy(hdr[36:], "data")
	binary.LittleEndian.PutUint32(hdr[40:], dataLen)
	if _, err := f.Seek(0, 0); err != nil {
		return fmt.Errorf("writeWAVHeader: %w", err)
	}
	if _, err := f.Write(hdr); err != nil {
		return fmt.Errorf("writeWAVHeader: %w", err)
	}
	return nil
}
