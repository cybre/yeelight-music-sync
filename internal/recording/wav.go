package recording

import (
	"encoding/binary"
	"io"

	"github.com/rotisserie/eris"
)

// writeWAVHeader writes the 44-byte header of a 16-bit mono PCM WAV file
// holding the given number of samples.
func writeWAVHeader(w io.Writer, sampleRate int, samples int64) error {
	data := uint32(samples * 2)
	h := struct {
		RIFF       [4]byte
		Size       uint32
		WAVE       [4]byte
		Fmt        [4]byte
		FmtSize    uint32
		Format     uint16
		Channels   uint16
		SampleRate uint32
		ByteRate   uint32
		Align      uint16
		Bits       uint16
		Data       [4]byte
		DataSize   uint32
	}{
		RIFF: [4]byte{'R', 'I', 'F', 'F'}, Size: 36 + data, WAVE: [4]byte{'W', 'A', 'V', 'E'},
		Fmt: [4]byte{'f', 'm', 't', ' '}, FmtSize: 16, Format: 1, Channels: 1,
		SampleRate: uint32(sampleRate), ByteRate: uint32(sampleRate) * 2, Align: 2, Bits: 16,
		Data: [4]byte{'d', 'a', 't', 'a'}, DataSize: data,
	}
	return binary.Write(w, binary.LittleEndian, h)
}

// readWAV reads a 16-bit mono PCM WAV file at sampleRate, as written by a
// Recorder. A file whose sizes were never filled in (the controller was
// killed) is read to its end. fileSize, if known, is the size of the whole
// file: room for the samples is then made once.
func readWAV(r io.Reader, sampleRate int, fileSize int64) ([]float64, error) {
	var riff [12]byte
	if _, err := io.ReadFull(r, riff[:]); err != nil || string(riff[0:4]) != "RIFF" || string(riff[8:12]) != "WAVE" {
		return nil, eris.New("not a WAV file")
	}
	for {
		var hdr [8]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil, eris.New("no audio data")
		}
		id, size := string(hdr[0:4]), binary.LittleEndian.Uint32(hdr[4:8])
		switch id {
		case "fmt ":
			var f struct {
				Format, Channels uint16
				SampleRate       uint32
				ByteRate         uint32
				Align, Bits      uint16
			}
			if err := binary.Read(r, binary.LittleEndian, &f); err != nil {
				return nil, eris.Wrap(err, "read format")
			}
			if f.Format != 1 || f.Channels != 1 || f.Bits != 16 || int(f.SampleRate) != sampleRate {
				return nil, eris.Errorf("unsupported audio: format %d, %d channels, %d bits, %d Hz", f.Format, f.Channels, f.Bits, f.SampleRate)
			}
			if _, err := io.CopyN(io.Discard, r, int64(size)-16); err != nil {
				return nil, eris.Wrap(err, "read format")
			}
		case "data":
			// To the end, whatever size says, a piece at a time: the file is
			// a quarter the size of its samples as float64.
			samples := make([]float64, 0, fileSize/2)
			buf := make([]byte, 1<<16)
			for {
				n, err := io.ReadFull(r, buf)
				for i := 0; i+1 < n; i += 2 {
					samples = append(samples, float64(int16(binary.LittleEndian.Uint16(buf[i:])))/32768)
				}
				if err == io.EOF || err == io.ErrUnexpectedEOF {
					break
				}
				if err != nil {
					return nil, eris.Wrap(err, "read audio")
				}
			}
			if size > 0 && int(size/2) <= len(samples) {
				samples = samples[:size/2]
			}
			return samples, nil
		default:
			if _, err := io.CopyN(io.Discard, r, int64(size)); err != nil {
				return nil, eris.New("no audio data")
			}
		}
	}
}
