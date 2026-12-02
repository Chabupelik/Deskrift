package encoder

import (
	"bytes"
	"encoding/binary"
	"os/exec"
	"testing"
)

func buildTestFLVTag(tagType byte, payload []byte) []byte {
	var out bytes.Buffer
	out.WriteByte(tagType)
	size := len(payload)
	out.WriteByte(byte(size >> 16))
	out.WriteByte(byte(size >> 8))
	out.WriteByte(byte(size))
	out.Write([]byte{0, 0, 0, 0, 0, 0, 0}) // timestamp(3)+ext(1)+streamID(3)
	out.Write(payload)
	var prev [4]byte
	binary.BigEndian.PutUint32(prev[:], uint32(11+size))
	out.Write(prev[:])
	return out.Bytes()
}

func TestFLVFrameReaderSynthetic(t *testing.T) {
	var stream bytes.Buffer
	// FLV header (9 bytes) + PreviousTagSize0 (4 bytes)
	stream.Write([]byte{'F', 'L', 'V', 0x01, 0x01, 0x00, 0x00, 0x00, 0x09, 0, 0, 0, 0})

	// AVCDecoderConfigurationRecord (SPS=0x67..., PPS=0x68...)
	sps := []byte{0x67, 0x42, 0xc0, 0x2a, 0x95}
	pps := []byte{0x68, 0xce, 0x3c, 0x80}
	var avcC bytes.Buffer
	avcC.Write([]byte{0x17, 0x00, 0x00, 0x00, 0x00}) // keyframe + seq header
	avcC.Write([]byte{0x01, 0x42, 0xc0, 0x2a, 0xff, 0xe1})
	_ = binary.Write(&avcC, binary.BigEndian, uint16(len(sps)))
	avcC.Write(sps)
	avcC.WriteByte(0x01)
	_ = binary.Write(&avcC, binary.BigEndian, uint16(len(pps)))
	avcC.Write(pps)
	stream.Write(buildTestFLVTag(9, avcC.Bytes()))

	// IDR video frame tag (AVCC length-prefixed slice)
	idrSlice := []byte{0x65, 0x88, 0x84, 0x21}
	var idrTag bytes.Buffer
	idrTag.Write([]byte{0x17, 0x01, 0x00, 0x00, 0x00})
	_ = binary.Write(&idrTag, binary.BigEndian, uint32(len(idrSlice)))
	idrTag.Write(idrSlice)
	stream.Write(buildTestFLVTag(9, idrTag.Bytes()))

	// P-frame tag
	pSlice := []byte{0x41, 0x9a, 0x22}
	var pTag bytes.Buffer
	pTag.Write([]byte{0x27, 0x01, 0x00, 0x00, 0x00})
	_ = binary.Write(&pTag, binary.BigEndian, uint32(len(pSlice)))
	pTag.Write(pSlice)
	stream.Write(buildTestFLVTag(9, pTag.Bytes()))

	r := NewFrameReader(&stream)

	f1, err := r.NextFrame()
	if err != nil {
		t.Fatalf("unexpected error reading IDR frame: %v", err)
	}
	if !f1.IsKey || f1.Codec != "avc1.42c02a" {
		t.Fatalf("unexpected key frame metadata: %+v", f1)
	}
	wantF1 := []byte{
		0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x2a, 0x95,
		0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80,
		0, 0, 0, 1, 0x65, 0x88, 0x84, 0x21,
	}
	if !bytes.Equal(f1.Data, wantF1) {
		t.Fatalf("IDR Annex B mismatch:\ngot:  %x\nwant: %x", f1.Data, wantF1)
	}

	f2, err := r.NextFrame()
	if err != nil {
		t.Fatalf("unexpected error reading P-frame: %v", err)
	}
	if f2.IsKey {
		t.Fatalf("expected P-frame IsKey=false")
	}
	wantF2 := []byte{0, 0, 0, 1, 0x41, 0x9a, 0x22}
	if !bytes.Equal(f2.Data, wantF2) {
		t.Fatalf("P-frame Annex B mismatch:\ngot:  %x\nwant: %x", f2.Data, wantF2)
	}
}

func TestFLVFrameReaderWithFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found in PATH")
	}
	cmd := exec.Command("ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=s=640x360:r=30:d=0.1",
		"-vf", "format=yuv420p",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency",
		"-profile:v", "baseline", "-g", "30",
		"-avioflags", "direct", "-flush_packets", "1", "-f", "flv", "pipe:1",
	)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ffmpeg failed: %v", err)
	}

	r := NewFrameReader(bytes.NewReader(out))
	frames := 0
	keys := 0
	for {
		f, err := r.NextFrame()
		if err != nil {
			break
		}
		frames++
		if f.IsKey {
			keys++
		}
		if !bytes.HasPrefix(f.Data, []byte{0, 0, 0, 1}) {
			t.Fatalf("frame %d missing Annex B start code", frames)
		}
	}
	if frames < 2 || keys < 1 {
		t.Fatalf("expected >=2 frames and >=1 keyframe, got frames=%d keys=%d", frames, keys)
	}
}

func TestFLVFrameReaderNVENCAndAnnexBFallback(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found in PATH")
	}
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=s=1280x720:r=30:d=0.1",
		"-vf", "format=yuv420p",
	}
	args = appendCodecArgs(args, "h264_nvenc", getProfile("medium"))
	// Replace pipe:1 target already appended by appendCodecArgs if needed:
	cmd := exec.Command("ffmpeg", args...)
	out, err := cmd.Output()
	if err == nil {
		r := NewFrameReader(bytes.NewReader(out))
		f, fErr := r.NextFrame()
		if fErr != nil {
			t.Fatalf("NVENC FLVFrameReader failed: %v", fErr)
		}
		if !f.IsKey || f.Codec == "" || !bytes.HasPrefix(f.Data, []byte{0, 0, 0, 1}) {
			t.Fatalf("unexpected NVENC frame: isKey=%v codec=%q prefix=%x", f.IsKey, f.Codec, f.Data[:min(8, len(f.Data))])
		}
	}

	// Verify Annex B inside FLV tag fallback (when avcC is empty)
	var stream bytes.Buffer
	stream.Write([]byte{'F', 'L', 'V', 0x01, 0x01, 0x00, 0x00, 0x00, 0x09, 0, 0, 0, 0})
	annexB := []byte{
		0x17, 0x01, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xc0, 0x28, 0x95,
		0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84, 0x21,
	}
	stream.Write(buildTestFLVTag(9, annexB))
	r := NewFrameReader(&stream)
	f, err := r.NextFrame()
	if err != nil {
		t.Fatalf("Annex B fallback failed: %v", err)
	}
	if !f.IsKey || f.Codec != "avc1.42c028" || !bytes.Equal(f.Data, annexB[5:]) {
		t.Fatalf("unexpected fallback frame: %+v", f)
	}
}
