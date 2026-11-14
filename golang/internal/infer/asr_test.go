package infer

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTranscribeReaderStreamsMultipart(t *testing.T) {
	var (
		gotHotwords []string
		gotFile     []byte
		gotFilename string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/asr/transcriptions" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			t.Fatalf("ParseMultipartForm: %v", err)
		}
		if err := json.Unmarshal([]byte(r.FormValue("hotwords")), &gotHotwords); err != nil {
			t.Fatalf("decode hotwords: %v", err)
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("FormFile: %v", err)
		}
		defer func() { _ = f.Close() }()
		gotFilename = hdr.Filename
		gotFile, _ = io.ReadAll(f)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"segments":[{"start_ms":0,"end_ms":1500,"spk":"S01","text":"你好世界"}]}`))
	}))
	defer srv.Close()

	audio := []byte("FAKE-AUDIO-STREAM-BYTES")
	segs, err := NewASR(srv.URL).TranscribeReader(context.Background(), "seg_0.m4s", bytes.NewReader(audio), []string{"UpSeek", "Redis"})
	if err != nil {
		t.Fatalf("TranscribeReader: %v", err)
	}
	if gotFilename != "seg_0.m4s" || !bytes.Equal(gotFile, audio) {
		t.Fatalf("file = (%q, %q)", gotFilename, gotFile)
	}
	if len(gotHotwords) != 2 || gotHotwords[0] != "UpSeek" {
		t.Fatalf("hotwords = %v", gotHotwords)
	}
	if len(segs) != 1 || segs[0].Text != "你好世界" || segs[0].Spk != "S01" {
		t.Fatalf("segments = %+v", segs)
	}
}

func TestTranscribeReaderEarlyServerErrorDoesNotLeakOrRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		http.Error(w, `{"error":"busy"}`, http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	largeAudio := bytes.Repeat([]byte("A"), 2<<20)
	_, err := NewASR(srv.URL).TranscribeReader(context.Background(), "seg_0.mka", bytes.NewReader(largeAudio), []string{"UpSeek"})
	if err == nil {
		t.Fatal("expected error on 503 response")
	}
}
