package encoder

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	flvTagVideo  = 9
	maxFLVTagLen = 32 * 1024 * 1024
)

type Frame struct {
	IsKey bool
	Codec string
	Data  []byte
}

// FrameReader reads an FLV byte stream produced by FFmpeg (-f flv) and emits
// complete H.264 Annex B Access Units immediately as each FLV video tag completes,
// eliminating the 1-frame lookahead delay of AUD-delimited Annex B parsing.
type FrameReader struct {
	r          *bufio.Reader
	headerRead bool
	nalLenSize int
	codec      string
	spsPps     []byte
	scratch    []byte
}

func NewFrameReader(r io.Reader) *FrameReader {
	return &FrameReader{
		r:          bufio.NewReaderSize(r, 256*1024),
		nalLenSize: 4,
		scratch:    make([]byte, 64*1024),
	}
}

func (fr *FrameReader) readHeader() error {
	var hdr [13]byte
	if _, err := io.ReadFull(fr.r, hdr[:]); err != nil {
		return err
	}
	if hdr[0] != 'F' || hdr[1] != 'L' || hdr[2] != 'V' {
		return fmt.Errorf("invalid FLV header: %x", hdr[:3])
	}
	dataOffset := binary.BigEndian.Uint32(hdr[5:9])
	if dataOffset < 9 {
		return fmt.Errorf("invalid FLV header size: %d", dataOffset)
	}
	if extra := int(dataOffset) - 9; extra > 0 {
		if _, err := io.CopyN(io.Discard, fr.r, int64(extra)); err != nil {
			return err
		}
	}
	fr.headerRead = true
	return nil
}

func (fr *FrameReader) NextFrame() (*Frame, error) {
	if !fr.headerRead {
		if err := fr.readHeader(); err != nil {
			return nil, err
		}
	}

	var tagHdr [11]byte
	for {
		if _, err := io.ReadFull(fr.r, tagHdr[:]); err != nil {
			return nil, err
		}

		tagType := tagHdr[0] & 0x1F
		dataSize := int(tagHdr[1])<<16 | int(tagHdr[2])<<8 | int(tagHdr[3])
		if dataSize < 0 || dataSize > maxFLVTagLen {
			return nil, fmt.Errorf("invalid FLV tag size: %d", dataSize)
		}

		need := dataSize + 4 // payload + PreviousTagSize
		if cap(fr.scratch) < need {
			fr.scratch = make([]byte, need)
		}
		buf := fr.scratch[:need]
		if _, err := io.ReadFull(fr.r, buf); err != nil {
			return nil, err
		}

		if tagType != flvTagVideo || dataSize < 5 {
			continue
		}

		payload := buf[:dataSize]
		frameType := payload[0] >> 4
		codecID := payload[0] & 0x0F
		if codecID != 7 { // 7 = AVC / H.264
			continue
		}

		avcType := payload[1]
		switch avcType {
		case 0: // AVCDecoderConfigurationRecord
			fr.parseAVCConfig(payload[5:])
		case 1: // AVC NALU Access Unit
			isKey := frameType == 1
			annexB, err := fr.avccToAnnexB(payload[5:], isKey)
			if err != nil || len(annexB) == 0 {
				continue
			}
			return &Frame{
				IsKey: isKey,
				Codec: fr.codec,
				Data:  annexB,
			}, nil
		case 2: // AVC end of sequence
			continue
		}
	}
}

func (fr *FrameReader) parseAVCConfig(avcC []byte) {
	if len(avcC) < 7 {
		return
	}
	fr.codec = fmt.Sprintf("avc1.%02x%02x%02x", avcC[1], avcC[2], avcC[3])
	fr.nalLenSize = int(avcC[4]&0x03) + 1
	if fr.nalLenSize < 1 || fr.nalLenSize > 4 {
		fr.nalLenSize = 4
	}

	var out []byte
	pos := 6
	numSPS := int(avcC[5] & 0x1F)
	for i := 0; i < numSPS; i++ {
		if pos+2 > len(avcC) {
			return
		}
		spsLen := int(binary.BigEndian.Uint16(avcC[pos : pos+2]))
		pos += 2
		if pos+spsLen > len(avcC) {
			return
		}
		out = append(out, 0x00, 0x00, 0x00, 0x01)
		out = append(out, avcC[pos:pos+spsLen]...)
		pos += spsLen
	}

	if pos >= len(avcC) {
		fr.spsPps = out
		return
	}
	numPPS := int(avcC[pos])
	pos++
	for i := 0; i < numPPS; i++ {
		if pos+2 > len(avcC) {
			break
		}
		ppsLen := int(binary.BigEndian.Uint16(avcC[pos : pos+2]))
		pos += 2
		if pos+ppsLen > len(avcC) {
			break
		}
		out = append(out, 0x00, 0x00, 0x00, 0x01)
		out = append(out, avcC[pos:pos+ppsLen]...)
		pos += ppsLen
	}
	fr.spsPps = out
}

func isAnnexBPayload(src []byte) bool {
	return bytes.HasPrefix(src, []byte{0x00, 0x00, 0x00, 0x01}) ||
		bytes.HasPrefix(src, []byte{0x00, 0x00, 0x01})
}

func (fr *FrameReader) extractCodecFromAnnexB(data []byte) {
	if fr.codec != "" {
		return
	}
	for i := 0; i+6 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 {
			start := 0
			if data[i+2] == 1 {
				start = i + 3
			} else if data[i+2] == 0 && data[i+3] == 1 {
				start = i + 4
			}
			if start > 0 && start+3 < len(data) && (data[start]&0x1F) == 7 {
				fr.codec = fmt.Sprintf("avc1.%02x%02x%02x", data[start+1], data[start+2], data[start+3])
				return
			}
		}
	}
}

func (fr *FrameReader) avccToAnnexB(src []byte, isKey bool) ([]byte, error) {
	// If extradata/avcC was empty, FFmpeg FLV may emit raw Annex B directly inside video tags.
	if len(fr.spsPps) == 0 && isAnnexBPayload(src) {
		out := make([]byte, len(src))
		copy(out, src)
		fr.extractCodecFromAnnexB(out)
		return out, nil
	}

	nLen := fr.nalLenSize
	if nLen == 0 {
		nLen = 4
	}

	// Fast path for standard 4-byte NALU lengths: overwrite length prefixes in-place
	if nLen == 4 {
		hasSPS := false
		off := 0
		for off+4 <= len(src) {
			nalSize := int(binary.BigEndian.Uint32(src[off : off+4]))
			if nalSize <= 0 || off+4+nalSize > len(src) {
				if isAnnexBPayload(src) {
					out := make([]byte, len(src))
					copy(out, src)
					fr.extractCodecFromAnnexB(out)
					return out, nil
				}
				return nil, errors.New("malformed AVCC NALU length")
			}
			nalType := src[off+4] & 0x1F
			if nalType == 7 {
				hasSPS = true
			}
			src[off] = 0x00
			src[off+1] = 0x00
			src[off+2] = 0x00
			src[off+3] = 0x01
			off += 4 + nalSize
		}
		if off != len(src) {
			return nil, errors.New("trailing bytes in AVCC payload")
		}

		prefixLen := 0
		if isKey && !hasSPS && len(fr.spsPps) > 0 {
			prefixLen = len(fr.spsPps)
		}
		out := make([]byte, prefixLen+len(src))
		if prefixLen > 0 {
			copy(out, fr.spsPps)
		}
		copy(out[prefixLen:], src)
		return out, nil
	}

	// Generic path for 1/2/3-byte NALU lengths
	out := make([]byte, 0, len(fr.spsPps)+len(src)+16)
	hasSPS := false
	off := 0
	var nals [][]byte
	for off+nLen <= len(src) {
		nalSize := 0
		for i := 0; i < nLen; i++ {
			nalSize = (nalSize << 8) | int(src[off+i])
		}
		if nalSize <= 0 || off+nLen+nalSize > len(src) {
			return nil, errors.New("malformed AVCC NALU length")
		}
		nal := src[off+nLen : off+nLen+nalSize]
		if nal[0]&0x1F == 7 {
			hasSPS = true
		}
		nals = append(nals, nal)
		off += nLen + nalSize
	}
	if off != len(src) {
		return nil, errors.New("trailing bytes in AVCC payload")
	}
	if isKey && !hasSPS && len(fr.spsPps) > 0 {
		out = append(out, fr.spsPps...)
	}
	for _, nal := range nals {
		out = append(out, 0x00, 0x00, 0x00, 0x01)
		out = append(out, nal...)
	}
	return out, nil
}
