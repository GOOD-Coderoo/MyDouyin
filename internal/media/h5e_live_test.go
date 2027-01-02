package media

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLiveVideoPESRepacking(t *testing.T) {
	// Exercise the full TS path with a shorter synthetic video sample.
	SetCMGDecryptNals(func(nals [][]byte) ([][]byte, error) {
		return [][]byte{nals[0][:len(nals[0])-2]}, nil
	})
	t.Cleanup(func() { SetCMGDecryptNals(nil) })
	for _, tc := range []struct {
		name      string
		size      int
		unbounded bool
	}{
		{"payload only", 184, false},
		{"zero length adaptation field", 183, false},
		{"one byte in last packet", 185, false},
		{"unbounded video", 186, true},
		{"existing PCR", 171, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pes := buildSyntheticPES(0xe0, 93600, 90000, []byte{0, 0, 1, 0x65})
			pes = append(pes, bytes.Repeat([]byte{0x44}, tc.size-len(pes))...)
			if !tc.unbounded {
				binary.BigEndian.PutUint16(pes[4:6], uint16(len(pes)-6))
			}
			var segment []byte
			for off := 0; off < len(pes); off += 184 {
				pkt := buildMinimalTSPacket(256, off == 0, pes[off:])
				pkt[3] |= byte(off / 184)
				if off == 0 && tc.size == 171 {
					copy(pkt[5:], []byte{0x50, 1, 2, 3, 4, 0x7e, 0})
				}
				segment = append(segment, pkt...)
			}
			audio := buildMinimalTSPacket(257, true, buildSyntheticPES(0xc0, 90000, 90000, []byte{1, 2, 3}))
			segment = append(segment, audio...)
			original := bytes.Clone(segment)
			got, changed := decryptCMGLiveTS(segment)
			if !changed || len(got) != len(segment) || !bytes.Equal(segment, original) {
				t.Fatal("expected an independent segment of the same size")
			}
			if !bytes.HasSuffix(got, audio) {
				t.Fatal("audio packet changed")
			}
			var actual []byte
			for off := 0; off < len(got)-tsPacketSize; off += tsPacketSize {
				pkt := got[off : off+tsPacketSize]
				payload, ok := tsPayload(pkt)
				if !ok || pkt[3]&15 != segment[off+3]&15 {
					t.Fatalf("lost payload or continuity at packet %d", off/tsPacketSize)
				}
				if off == 0 && tc.size == 171 {
					if !bytes.Equal(pkt[5:12], original[5:12]) {
						t.Fatal("PCR or random access flag changed")
					}
				} else if len(payload) < 183 && pkt[5] != 0 {
					t.Fatalf("unexpected adaptation flags %02x", pkt[5])
				}
				actual = append(actual, payload...)
			}
			want := pes[:len(pes)-2]
			if !tc.unbounded {
				binary.BigEndian.PutUint16(want[4:6], uint16(len(want)-6))
			}
			if !bytes.Equal(actual, want) {
				t.Fatalf("repacked PES has length field %d, want %d, or payload differs", binary.BigEndian.Uint16(actual[4:6]), binary.BigEndian.Uint16(want[4:6]))
			}
		})
	}
}

func TestLiveVideoPESUsesAvailableStuffing(t *testing.T) {
	for _, n := range []int{1, 2, 3} {
		pes := buildSyntheticPES(0xe0, 0, 0, []byte{0, 0, 1, 0x65})
		pes = append(pes, bytes.Repeat([]byte{0x44}, 181-len(pes))...)
		pkt := buildMinimalTSPacket(256, true, pes)
		plan, ok := h5eParsePES(pes, []h5eSpan{{payloadSize: len(pes)}})
		if !ok {
			t.Fatal("missing synthetic PES")
		}
		extra := bytes.Repeat([]byte{0x11}, n)
		plan.nals[0].out = append(plan.nals[0].nal, extra...)
		if !plan.writePES(pkt) {
			t.Fatalf("failed to use %d bytes of stuffing", n)
		}
		got, ok := tsPayload(pkt)
		if !ok || !bytes.Equal(got, append(pes, extra...)) {
			t.Fatalf("payload corrupted after growing by %d bytes", n)
		}
	}
}

func TestLiveVideoProcessingFailureReturnsBadGateway(t *testing.T) {
	segment, _ := buildCMGTestTS()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(segment)
	}))
	defer up.Close()
	route := &proxyRoute{client: up.Client()}
	t.Cleanup(func() { SetCMGDecryptNals(nil) })
	for _, tc := range []struct {
		name string
		out  [][]byte
		err  error
	}{
		{"processing error", nil, errors.New("test error")},
		{"incomplete output", [][]byte{{0x41}, nil}, nil},
		{"insufficient space", [][]byte{{0x41}, bytes.Repeat([]byte{0x65}, len(segment))}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			SetCMGDecryptNals(func([][]byte) ([][]byte, error) { return tc.out, tc.err })
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/seg.ts", nil)
			route.serveCMGSegment(t.Context(), rec, req, up.URL)
			if rec.Code != http.StatusBadGateway || bytes.Contains(rec.Body.Bytes(), segment[:tsPacketSize]) {
				t.Fatalf("served failed segment: status=%d bytes=%d", rec.Code, rec.Body.Len())
			}
		})
	}
}

func TestH5EUnmaskSliceRestoresMiddleBlock(t *testing.T) {
	t.Parallel()
	// The middle block of a CCTV-1 P slice as the official module returned it,
	// and the same bytes in the source RBSP (live capture, 2026-12-16).
	masked, _ := hex.DecodeString("bbd5abea053709ca891e840e7f79be01")
	source, _ := hex.DecodeString("5c34a6ba2d091d35da3946f4c30ea390")
	dec := append(bytes.Repeat([]byte{0x11}, 16), masked...)
	got := h5eUnmaskSlice(dec)
	want := append(bytes.Repeat([]byte{0x11}, 16), source...)
	if !bytes.Equal(got, want) {
		t.Fatalf("got %x want %x", got, want)
	}
}

func TestH5EUnmaskSliceEscapesOnlyStartCodes(t *testing.T) {
	t.Parallel()
	// The module output keeps its own 00 00 03; a start code inside the NAL
	// must still be escaped for the TS.
	dec := append([]byte{0x41, 0x00, 0x00, 0x03, 0x05, 0x00, 0x00, 0x01}, bytes.Repeat([]byte{0x11}, 40)...)
	got := h5eUnmaskSlice(dec)
	want := []byte{0x41, 0x00, 0x00, 0x03, 0x05, 0x00, 0x00, 0x03, 0x01}
	if !bytes.HasPrefix(got, want) {
		t.Fatalf("got %x want prefix %x", got[:10], want)
	}
}

func TestH5ENormalizeSPSReservedBits(t *testing.T) {
	t.Parallel()
	in := []byte{0x67, 0x64, 0x02, 0x28, 0xac}
	got := h5eNormalizeSPS(in)
	want := []byte{0x67, 0x64, 0x00, 0x28, 0xac}
	if !bytes.Equal(got, want) {
		t.Fatalf("got %x want %x", got, want)
	}
	if in[2] != 0x02 {
		t.Fatalf("normalize mutated its input")
	}
}

func TestH5EPrepareSliceForModule(t *testing.T) {
	t.Parallel()
	makeSlice := func(size int) []byte {
		b := bytes.Repeat([]byte{0x44}, size)
		b[0] = 0x41
		return b
	}

	t.Run("small slice untouched", func(t *testing.T) {
		in := makeSlice(8192)
		copy(in[10:], []byte{0, 0, 3, 3, 0})
		got := h5ePrepareSliceForModule(in)
		if !bytes.Equal(got, in) {
			t.Fatalf("modified slice at threshold length %d", len(in))
		}
	})

	t.Run("prefix 00 00 03 03 00 collapsed and padded", func(t *testing.T) {
		in := makeSlice(12000)
		copy(in[20:], []byte{0, 0, 3, 3, 0})
		got := h5ePrepareSliceForModule(in)
		if len(got) != 12000 {
			t.Fatalf("got len %d want 12000", len(got))
		}
		if !bytes.Equal(got[20:25], []byte{0, 0, 3, 0, 0x44}) {
			t.Fatalf("got prefix %x", got[20:25])
		}
		if got[len(got)-1] != 0 {
			t.Fatalf("expected 1 trailing pad byte, got %x", got[len(got)-4:])
		}
	})

	t.Run("prefix 00 00 03 03 05 collapsed without pad", func(t *testing.T) {
		in := makeSlice(12000)
		copy(in[20:], []byte{0, 0, 3, 3, 5})
		got := h5ePrepareSliceForModule(in)
		if len(got) != 11999 {
			t.Fatalf("got len %d want 11999", len(got))
		}
		if !bytes.Equal(got[20:25], []byte{0, 0, 3, 5, 0x44}) {
			t.Fatalf("got prefix %x", got[20:25])
		}
	})

	t.Run("triple 03 collapsed only once", func(t *testing.T) {
		in := makeSlice(12000)
		copy(in[20:], []byte{0, 0, 3, 3, 3})
		got := h5ePrepareSliceForModule(in)
		if len(got) != 12000 {
			t.Fatalf("got len %d want 12000", len(got))
		}
		if !bytes.Equal(got[20:25], []byte{0, 0, 3, 3, 0x44}) {
			t.Fatalf("got prefix %x", got[20:25])
		}
		if got[len(got)-1] != 0 {
			t.Fatalf("expected 1 trailing pad byte, got %x", got[len(got)-4:])
		}
	})

	t.Run("boundary shift into prefix handled", func(t *testing.T) {
		in := makeSlice(12000)
		copy(in[20:], []byte{0, 0, 3, 3, 0})
		copy(in[3806:], []byte{0, 0, 3, 3, 0})
		got := h5ePrepareSliceForModule(in)
		if len(got) != 12000 {
			t.Fatalf("got len %d want 12000", len(got))
		}
		if !bytes.Equal(got[20:25], []byte{0, 0, 3, 0, 0x44}) {
			t.Fatalf("got prefix %x", got[20:25])
		}
		if !bytes.Equal(got[3805:3810], []byte{0, 0, 3, 0, 0x44}) {
			t.Fatalf("got boundary %x", got[3805:3810])
		}
		if !bytes.Equal(got[len(got)-2:], []byte{0, 0}) {
			t.Fatalf("expected 2 trailing pad bytes, got %x", got[len(got)-4:])
		}
	})
}
