package trace

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

// Minimal zero-dependency reader for pprof protobuf profiles
// (google.perftools.profiles.Profile, gzip-compressed or raw).

type pprofProfile struct {
	SampleTypes []pprofValueType
	Samples     []pprofSample
	Locations   map[uint64]pprofLocation
	Functions   map[uint64]pprofFunction
	Strings     []string
}

type pprofValueType struct {
	Type string
	Unit string
}

type pprofSample struct {
	LocationIDs []uint64
	Values      []int64
}

type pprofLocation struct {
	ID    uint64
	Lines []pprofLine
}

type pprofLine struct {
	FunctionID uint64
	Line       int64
}

type pprofFunction struct {
	ID         uint64
	NameIdx    int64
	SysNameIdx int64
	FileIdx    int64
	StartLine  int64
}

func (p *pprofProfile) str(idx int64) string {
	if idx < 0 || int(idx) >= len(p.Strings) {
		return ""
	}
	return p.Strings[idx]
}

func readPprofFile(path string) (*pprofProfile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parsePprofBytes(raw)
}

func parsePprofBytes(raw []byte) (*pprofProfile, error) {
	// Decompress gzip if magic header 0x1f 0x8b is present.
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("gunzip pprof: %w", err)
		}
		defer gz.Close()
		decompressed, err := io.ReadAll(io.LimitReader(gz, 64<<20))
		if err != nil {
			return nil, fmt.Errorf("read gunzipped pprof: %w", err)
		}
		raw = decompressed
	}

	p := &pprofProfile{
		Locations: make(map[uint64]pprofLocation),
		Functions: make(map[uint64]pprofFunction),
	}
	type rawVT struct{ t, u int64 }
	var rawTypes []rawVT

	b := raw
	for len(b) > 0 {
		num, wire, n := consumeTag(b)
		if n <= 0 {
			return nil, fmt.Errorf("corrupt pprof tag")
		}
		b = b[n:]
		switch {
		case num == 1 && wire == 2: // sample_type
			msg, m := consumeBytes(b)
			if m <= 0 {
				return nil, fmt.Errorf("corrupt sample_type")
			}
			b = b[m:]
			t, u := decodeValueType(msg)
			rawTypes = append(rawTypes, rawVT{t, u})
		case num == 2 && wire == 2: // sample
			msg, m := consumeBytes(b)
			if m <= 0 {
				return nil, fmt.Errorf("corrupt sample")
			}
			b = b[m:]
			p.Samples = append(p.Samples, decodeSample(msg))
		case num == 4 && wire == 2: // location
			msg, m := consumeBytes(b)
			if m <= 0 {
				return nil, fmt.Errorf("corrupt location")
			}
			b = b[m:]
			loc := decodeLocation(msg)
			p.Locations[loc.ID] = loc
		case num == 5 && wire == 2: // function
			msg, m := consumeBytes(b)
			if m <= 0 {
				return nil, fmt.Errorf("corrupt function")
			}
			b = b[m:]
			fn := decodeFunction(msg)
			p.Functions[fn.ID] = fn
		case num == 6 && wire == 2: // string_table
			msg, m := consumeBytes(b)
			if m <= 0 {
				return nil, fmt.Errorf("corrupt string_table")
			}
			b = b[m:]
			p.Strings = append(p.Strings, string(msg))
		default:
			m := skipField(b, wire)
			if m <= 0 {
				return nil, fmt.Errorf("corrupt pprof field %d wire %d", num, wire)
			}
			b = b[m:]
		}
	}

	for _, vt := range rawTypes {
		p.SampleTypes = append(p.SampleTypes, pprofValueType{
			Type: p.str(vt.t),
			Unit: p.str(vt.u),
		})
	}
	return p, nil
}

func decodeValueType(b []byte) (tIdx, uIdx int64) {
	for len(b) > 0 {
		num, wire, n := consumeTag(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return
			}
			tIdx = int64(v)
			b = b[m:]
		case num == 2 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return
			}
			uIdx = int64(v)
			b = b[m:]
		default:
			m := skipField(b, wire)
			if m <= 0 {
				return
			}
			b = b[m:]
		}
	}
	return
}

func decodeSample(b []byte) pprofSample {
	var s pprofSample
	for len(b) > 0 {
		num, wire, n := consumeTag(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && wire == 0: // unpacked location_id
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return s
			}
			s.LocationIDs = append(s.LocationIDs, v)
			b = b[m:]
		case num == 1 && wire == 2: // packed location_id
			msg, m := consumeBytes(b)
			if m <= 0 {
				return s
			}
			b = b[m:]
			for len(msg) > 0 {
				v, k := binary.Uvarint(msg)
				if k <= 0 {
					break
				}
				s.LocationIDs = append(s.LocationIDs, v)
				msg = msg[k:]
			}
		case num == 2 && wire == 0: // unpacked value
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return s
			}
			s.Values = append(s.Values, int64(v))
			b = b[m:]
		case num == 2 && wire == 2: // packed value
			msg, m := consumeBytes(b)
			if m <= 0 {
				return s
			}
			b = b[m:]
			for len(msg) > 0 {
				v, k := binary.Uvarint(msg)
				if k <= 0 {
					break
				}
				s.Values = append(s.Values, int64(v))
				msg = msg[k:]
			}
		default:
			m := skipField(b, wire)
			if m <= 0 {
				return s
			}
			b = b[m:]
		}
	}
	return s
}

func decodeLocation(b []byte) pprofLocation {
	var loc pprofLocation
	for len(b) > 0 {
		num, wire, n := consumeTag(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return loc
			}
			loc.ID = v
			b = b[m:]
		case num == 4 && wire == 2:
			msg, m := consumeBytes(b)
			if m <= 0 {
				return loc
			}
			b = b[m:]
			loc.Lines = append(loc.Lines, decodeLine(msg))
		default:
			m := skipField(b, wire)
			if m <= 0 {
				return loc
			}
			b = b[m:]
		}
	}
	return loc
}

func decodeLine(b []byte) pprofLine {
	var ln pprofLine
	for len(b) > 0 {
		num, wire, n := consumeTag(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return ln
			}
			ln.FunctionID = v
			b = b[m:]
		case num == 2 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return ln
			}
			ln.Line = int64(v)
			b = b[m:]
		default:
			m := skipField(b, wire)
			if m <= 0 {
				return ln
			}
			b = b[m:]
		}
	}
	return ln
}

func decodeFunction(b []byte) pprofFunction {
	var fn pprofFunction
	for len(b) > 0 {
		num, wire, n := consumeTag(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return fn
			}
			fn.ID = v
			b = b[m:]
		case num == 2 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return fn
			}
			fn.NameIdx = int64(v)
			b = b[m:]
		case num == 3 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return fn
			}
			fn.SysNameIdx = int64(v)
			b = b[m:]
		case num == 4 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return fn
			}
			fn.FileIdx = int64(v)
			b = b[m:]
		case num == 5 && wire == 0:
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return fn
			}
			fn.StartLine = int64(v)
			b = b[m:]
		default:
			m := skipField(b, wire)
			if m <= 0 {
				return fn
			}
			b = b[m:]
		}
	}
	return fn
}

func consumeTag(b []byte) (fieldNum int, wireType int, n int) {
	v, m := binary.Uvarint(b)
	if m <= 0 {
		return 0, 0, 0
	}
	return int(v >> 3), int(v & 7), m
}

func consumeBytes(b []byte) ([]byte, int) {
	l, m := binary.Uvarint(b)
	if m <= 0 || uint64(len(b)-m) < l {
		return nil, 0
	}
	return b[m : m+int(l)], m + int(l)
}

func skipField(b []byte, wire int) int {
	switch wire {
	case 0:
		_, m := binary.Uvarint(b)
		return m
	case 1:
		if len(b) < 8 {
			return 0
		}
		return 8
	case 2:
		_, m := consumeBytes(b)
		return m
	case 5:
		if len(b) < 4 {
			return 0
		}
		return 4
	default:
		return 0
	}
}
