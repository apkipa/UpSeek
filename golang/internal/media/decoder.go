package media

/*
#cgo pkg-config: libavformat libavcodec libavutil libswscale
#include <libavformat/avformat.h>
#include <libavcodec/avcodec.h>
#include <libavutil/error.h>
#include <libavutil/imgutils.h>
#include <libswscale/swscale.h>
#include <stdlib.h>

static int err_eagain(void) { return AVERROR(EAGAIN); }
static int err_eof(void) { return AVERROR_EOF; }
static AVRational stream_tb(AVStream *st) { return st->time_base; }
static AVCodecParameters *stream_par(AVStream *st) { return st->codecpar; }
static int64_t stream_start(AVStream *st) { return st->start_time; }
static int format_has_start(AVFormatContext *f) { return f->start_time != AV_NOPTS_VALUE; }
static int64_t format_start(AVFormatContext *f, AVStream *st) {
	return av_rescale_q(f->start_time, AV_TIME_BASE_Q, st->time_base);
}
static AVStream *stream_at(AVFormatContext *f, int idx) { return f->streams[idx]; }
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

// Info is the subset of container metadata the pipeline needs.
type Info struct {
	DurationSec float64
	Width       int
	Height      int
}

// Probe reads container duration and video geometry.
func Probe(path string) (Info, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))

	var f *C.AVFormatContext
	if rc := C.avformat_open_input(&f, cpath, nil, nil); rc < 0 {
		return Info{}, fmt.Errorf("open %s: %s", path, avErr(int(rc)))
	}
	defer C.avformat_close_input(&f)

	if rc := C.avformat_find_stream_info(f, nil); rc < 0 {
		return Info{}, fmt.Errorf("stream info %s: %s", path, avErr(int(rc)))
	}

	info := Info{}
	if f.duration > 0 {
		info.DurationSec = float64(f.duration) / float64(C.AV_TIME_BASE)
	}
	idx := C.av_find_best_stream(f, C.AVMEDIA_TYPE_VIDEO, -1, -1, nil, 0)
	if idx >= 0 {
		st := C.stream_at(f, idx)
		par := C.stream_par(st)
		if par != nil {
			info.Width = int(par.width)
			info.Height = int(par.height)
		}
	}
	return info, nil
}

// Decoder walks decoded video frames one by one. The caller owns folding; this
// type only exposes the Y-plane gray thumbnail and a scaled RGB rendition.
type Decoder struct {
	fmtCtx   *C.AVFormatContext
	codec    *C.AVCodecContext
	stream   C.int
	timeBase C.AVRational
	startTS  C.int64_t
	info     Info
	frame    *C.AVFrame
	packet   *C.AVPacket

	swsGray *C.struct_SwsContext
	grayBuf *C.uint8_t

	swsRGB  *C.struct_SwsContext
	rgbW    int
	rgbH    int
	rgbBuf  *C.uint8_t
	rgbSize C.int
}

// Info returns container duration and video geometry read when opening the file.
func (d *Decoder) Info() Info { return d.info }

// OpenDecoder sets up demux + decode for the first video stream.
func OpenDecoder(path string) (*Decoder, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))

	var f *C.AVFormatContext
	if rc := C.avformat_open_input(&f, cpath, nil, nil); rc < 0 {
		return nil, fmt.Errorf("open: %s", avErr(int(rc)))
	}
	if rc := C.avformat_find_stream_info(f, nil); rc < 0 {
		C.avformat_close_input(&f)
		return nil, fmt.Errorf("stream info: %s", avErr(int(rc)))
	}

	idx := C.av_find_best_stream(f, C.AVMEDIA_TYPE_VIDEO, -1, -1, nil, 0)
	if idx < 0 {
		C.avformat_close_input(&f)
		return nil, errors.New("no video stream")
	}
	st := C.stream_at(f, idx)
	par := C.stream_par(st)
	dec := C.avcodec_find_decoder(par.codec_id)
	if dec == nil {
		C.avformat_close_input(&f)
		return nil, errors.New("no decoder")
	}
	cc := C.avcodec_alloc_context3(dec)
	if cc == nil {
		C.avformat_close_input(&f)
		return nil, errors.New("alloc codec context")
	}
	if rc := C.avcodec_parameters_to_context(cc, par); rc < 0 {
		C.avcodec_free_context(&cc)
		C.avformat_close_input(&f)
		return nil, fmt.Errorf("params to context: %s", avErr(int(rc)))
	}
	if rc := C.avcodec_open2(cc, dec, nil); rc < 0 {
		C.avcodec_free_context(&cc)
		C.avformat_close_input(&f)
		return nil, fmt.Errorf("open codec: %s", avErr(int(rc)))
	}

	info := Info{Width: int(par.width), Height: int(par.height)}
	if f.duration > 0 {
		info.DurationSec = float64(f.duration) / float64(C.AV_TIME_BASE)
	}
	d := &Decoder{
		fmtCtx:   f,
		codec:    cc,
		stream:   idx,
		timeBase: C.stream_tb(st),
		info:     info,
		frame:    C.av_frame_alloc(),
		packet:   C.av_packet_alloc(),
	}
	// Normalize against the container start_time (§4.1), which is in AV_TIME_BASE
	// units and must be rescaled into the stream time base. Fall back to the
	// stream start_time for containers that do not carry one.
	if C.format_has_start(f) != 0 {
		d.startTS = C.format_start(f, st)
	} else if start := C.stream_start(st); start != 0 {
		d.startTS = start
	}
	return d, nil
}

// Next decodes the next frame. It returns the presentation time in seconds
// relative to the first frame and a 64x64 grayscale thumbnail borrowed from the
// decoder's internal buffer (valid until the next Next or Close call).
func (d *Decoder) Next() (float64, []byte, bool, error) {
	for {
		rc := C.avcodec_receive_frame(d.codec, d.frame)
		if rc == 0 {
			ts := float64(C.av_q2d(d.timeBase)) * float64(d.frame.best_effort_timestamp-d.startTS)
			gray, err := d.grayOf(d.frame)
			return ts, gray, true, err
		}
		if rc == C.err_eof() {
			return 0, nil, false, nil
		}
		if rc != C.err_eagain() {
			return 0, nil, false, fmt.Errorf("decode: %s", avErr(int(rc)))
		}

		for {
			if rc := C.av_read_frame(d.fmtCtx, d.packet); rc < 0 {
				C.avcodec_send_packet(d.codec, nil)
				break
			}
			if d.packet.stream_index == d.stream {
				if rc := C.avcodec_send_packet(d.codec, d.packet); rc < 0 && rc != C.err_eagain() {
					C.av_packet_unref(d.packet)
					return 0, nil, false, fmt.Errorf("send packet: %s", avErr(int(rc)))
				}
				C.av_packet_unref(d.packet)
				break
			}
			C.av_packet_unref(d.packet)
		}
	}
}

// RGB resizes the current frame to w x h and returns packed RGB24.
func (d *Decoder) RGB(w, h int) ([]byte, error) {
	if d.swsRGB == nil || d.rgbW != w || d.rgbH != h {
		if d.swsRGB != nil {
			C.sws_freeContext(d.swsRGB)
			C.av_free(unsafe.Pointer(d.rgbBuf))
			d.rgbBuf = nil
		}
		d.swsRGB = C.sws_getContext(d.codec.width, d.codec.height, d.codec.pix_fmt,
			C.int(w), C.int(h), C.AV_PIX_FMT_RGB24, C.SWS_BILINEAR, nil, nil, nil)
		if d.swsRGB == nil {
			return nil, errors.New("sws rgb context")
		}
		size := int(C.av_image_get_buffer_size(C.AV_PIX_FMT_RGB24, C.int(w), C.int(h), 1))
		d.rgbBuf = (*C.uint8_t)(C.av_malloc(C.size_t(size)))
		d.rgbSize = C.int(size)
		d.rgbW, d.rgbH = w, h
	}

	dst := []*C.uint8_t{d.rgbBuf}
	dstStride := []C.int{C.int(w * 3)}
	C.sws_scale(d.swsRGB, &d.frame.data[0], &d.frame.linesize[0], 0, d.codec.height, &dst[0], &dstStride[0])
	return C.GoBytes(unsafe.Pointer(d.rgbBuf), d.rgbSize), nil
}

func (d *Decoder) grayOf(frame *C.AVFrame) ([]byte, error) {
	if d.swsGray == nil {
		d.swsGray = C.sws_getContext(d.codec.width, d.codec.height, d.codec.pix_fmt,
			C.int(graySize), C.int(graySize), C.AV_PIX_FMT_GRAY8, C.SWS_AREA, nil, nil, nil)
		if d.swsGray == nil {
			return nil, errors.New("sws gray context")
		}
		d.grayBuf = (*C.uint8_t)(C.av_malloc(graySize * graySize))
	}
	dst := []*C.uint8_t{d.grayBuf}
	dstStride := []C.int{C.int(graySize)}
	C.sws_scale(d.swsGray, &frame.data[0], &frame.linesize[0], 0, d.codec.height, &dst[0], &dstStride[0])
	// Borrowed view instead of C.GoBytes: folded frames stay allocation-free, and
	// Fold copies the pixels only when a frame becomes an anchor (§4.1).
	return unsafe.Slice((*byte)(unsafe.Pointer(d.grayBuf)), graySize*graySize), nil
}

func (d *Decoder) Close() {
	if d.swsGray != nil {
		C.sws_freeContext(d.swsGray)
	}
	if d.rgbBuf != nil {
		C.av_free(unsafe.Pointer(d.rgbBuf))
	}
	if d.swsRGB != nil {
		C.sws_freeContext(d.swsRGB)
	}
	if d.frame != nil {
		C.av_frame_free(&d.frame)
	}
	if d.packet != nil {
		C.av_packet_free(&d.packet)
	}
	if d.codec != nil {
		C.avcodec_free_context(&d.codec)
	}
	if d.fmtCtx != nil {
		C.avformat_close_input(&d.fmtCtx)
	}
}

const graySize = 64

func avErr(code int) string {
	var buf [C.AV_ERROR_MAX_STRING_SIZE]byte
	C.av_strerror(C.int(code), (*C.char)(unsafe.Pointer(&buf[0])), C.size_t(len(buf)))
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	return string(buf[:n])
}
