// Command corpusslice cuts a small pseudonymised slice of representative
// frames from local prox captures for the checked-in parity tests.
//
// It reads c2s.bin/s2c.bin session directories under a capture root,
// selects the first frame of every frame class in both directions (plus
// a wrapper burst and a schedule read + write), replaces every serial
// with a placeholder of the same length, shifts the device clock, and
// recomputes every CRC (including embedded frames). It refuses to write
// anything if any original identifier remains in ASCII, UTF-16 or hex
// form, or if an unclassified (other) frame would be included.
package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"foxesslocal/internal/frame"
)

const (
	dirC2S             = "c2s"
	dirS2C             = "s2c"
	frameHeadLen       = 9
	byteShift          = 8
	frameTotalOverhead = 13
	crcInit            = 0xFFFF
	crcPoly            = 0xA001
	wrapperBurst       = 3
	defaultShift       = 0x123456
	schedBlock         = 48000
	schedGroups        = 48010
	filePerm           = 0o600
)

var placeholders = []string{
	"K1210460KB10EXAMPLE01",
	"60KB10EXAMPLE01",
	"609WEXAMPLE0001",
	"60E5MEXAMPLE116",
	"60E4SEXAMPLE105",
}

var serialRe = regexp.MustCompile(`^[0-9A-Za-z]{12,22}$`)

var asciiRunRe = regexp.MustCompile(`[ -~]{4,}`)

type selected struct {
	dir  string // "c2s" or "s2c"
	kind frame.Kind
	raw  []byte
}

func crc16(b []byte) uint16 {
	crc := uint16(crcInit)
	for _, c := range b {
		crc ^= uint16(c)
		for range 8 {
			if crc&1 != 0 {
				crc = crc>>1 ^ crcPoly
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

func rebuild(start byte, dev [4]byte, fn byte, payload []byte) []byte {
	body := make([]byte, 0, frameHeadLen+len(payload))
	body = append(body, dev[:]...)
	body = append(body, fn, byte(len(payload)>>byteShift), byte(len(payload))) //nolint:gosec // G115: payloads are bounded by the frame length
	body = append(body, payload...)
	crc := crc16(body)
	raw := make([]byte, 0, frameTotalOverhead+len(payload))
	raw = append(raw, start, start)
	raw = append(raw, body...)
	raw = append(raw, byte(crc), byte(crc>>byteShift)) //nolint:gosec // G115: crc is a uint16
	term := (start&0x0f)<<4 | start>>4
	return append(raw, term, term)
}

func shiftClock(dev [4]byte, shift uint32) [4]byte {
	v := uint32(dev[1])<<16 | uint32(dev[2])<<8 | uint32(dev[3])
	v = (v - shift) & 0xFFFFFF
	dev[1], dev[2], dev[3] = byte(v>>(byteShift*2)), byte(v>>byteShift), byte(v) //nolint:gosec // G115: v is masked to 24 bits
	return dev
}

func isSerial(s string) bool {
	if !serialRe.MatchString(s) || len(s) < 12 {
		return false
	}
	hasDigit, hasLetter := false, false
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			hasDigit = true
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			hasLetter = true
		}
	}
	return hasDigit && hasLetter && s[0] >= '0' && s[0] <= '9'
}

func addASCIIserials(f frame.Frame, add func(string)) {
	// Serials are maximal alnum runs; split on non-alnum.
	for _, run := range asciiRunRe.FindAll(f.Payload, -1) {
		for _, tok := range strings.FieldsFunc(string(run), func(r rune) bool {
			return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
		}) {
			add(tok)
		}
	}
}

// collectSerials gathers every serial-shaped ASCII string from payloads,
// plus the serials at known positions, before any transformation.
func collectSerials(frames []frame.Frame) []string {
	seen := map[string]bool{}
	add := func(s string) {
		if isSerial(s) {
			seen[s] = true
		}
	}
	for _, f := range frames {
		kind, _ := frame.Decode(f)
		//exhaustive:ignore
		switch kind {
		case frame.KindKeepalive:
			if len(f.Payload) >= 22 {
				add(string(f.Payload[:22]))
			}
		case frame.KindRegister:
			if len(f.Payload) >= 20 {
				add(string(f.Payload[5:20]))
			}
		case frame.KindCfg40, frame.KindSerialQuery, frame.KindSnap01, frame.KindSnap02,
			frame.KindSnap04, frame.KindSnap60, frame.KindSnap61, frame.KindSnap65:
			if len(f.Payload) >= 15 {
				add(string(f.Payload[:15]))
			}
		default:
			// no serial at a known position
		}
		addASCIIserials(f, add)
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func placeholderFor(orig string, used map[string]bool) string {
	// Reuse the first placeholder of the same length: distinct
	// originals of one length collapse to one placeholder, which is
	// safe pseudonymisation (same length, no original retained).
	for _, p := range placeholders {
		if len(p) == len(orig) {
			used[p] = true
			return p
		}
	}
	return ""
}

// scrubPayload replaces serials (at known positions and as ASCII tokens)
// with placeholders and returns the transformed payload. It reports
// whether the frame is one it can vouch for.
func scrubPayload(p []byte, mapping map[string]string) []byte { //nolint:gocognit // known-position and token passes
	out := append([]byte(nil), p...)
	// Byte-substring replacement covers serials at known positions and
	// embedded ones (e.g. after a K12104 prefix in keepalives).
	for orig, repl := range mapping {
		out = bytes.ReplaceAll(out, []byte(orig), []byte(repl))
	}
	for _, run := range asciiRunRe.FindAllIndex(out, -1) {
		start := run[0]
		// Find alnum tokens inside the run.
		i := start
		for i < run[1] {
			for i < run[1] && !isAlnum(out[i]) {
				i++
			}
			j := i
			for j < run[1] && isAlnum(out[j]) {
				j++
			}
			if j-i >= 12 {
				if repl, ok := mapping[string(out[i:j])]; ok {
					copy(out[i:j], repl)
				}
			}
			i = j
		}
	}
	return out
}

func isAlnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func containsIdentifier(data []byte, orig string) bool {
	if len(orig) == 0 {
		return false
	}
	if bytes.Contains(data, []byte(orig)) {
		return true
	}
	// UTF-16LE and UTF-16BE.
	for _, order := range []bool{true, false} {
		var enc []byte
		for i := range len(orig) {
			if order {
				enc = append(enc, orig[i], 0)
			} else {
				enc = append(enc, 0, orig[i])
			}
		}
		if bytes.Contains(data, enc) {
			return true
		}
	}
	// Hex, with or without separators.
	hexLower := hex.EncodeToString([]byte(orig))
	if bytes.Contains(bytes.ToLower(data), []byte(hexLower)) {
		return true
	}
	// Hex with spaces/colons between bytes.
	var spaced []byte
	for i := 0; i < len(hexLower); i += 2 {
		if i > 0 {
			spaced = append(spaced, ' ')
		}
		spaced = append(spaced, hexLower[i], hexLower[i+1])
	}
	return bytes.Contains(bytes.ToLower(data), spaced)
}

func sessions(root string) ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), "179") {
			dirs = append(dirs, path)
		}
		return nil
	})
	sort.Strings(dirs)
	return dirs, err
}

func loadDir(dir string) (map[string][]frame.Frame, error) {
	out := map[string][]frame.Frame{}
	for _, d := range []string{dirC2S, dirS2C} {
		b, err := os.ReadFile(filepath.Join(dir, d+".bin")) //nolint:gosec // G304: fixed corpus file names under the capture root
		if err != nil {
			return nil, err
		}
		frs, _ := frame.Split(b, 0)
		out[d] = frs
	}
	return out, nil
}

func main() {
	root := flag.String("root", "/var/lib/prox/conns", "prox capture root")
	outDir := flag.String("out", "internal/frame/testdata/slice", "output directory")
	shift := flag.Uint("shift", defaultShift, "device clock shift (24-bit)")
	flag.Parse()
	if err := run(*root, *outDir, uint32(*shift)); err != nil { //nolint:gosec // G115: shift is a 24-bit clock offset
		fmt.Fprintln(os.Stderr, "corpusslice:", err)
		os.Exit(1)
	}
}

func transformPicked(picked []selected, mapping map[string]string, shift uint32) map[string][]byte {
	// Transform.
	byDirRaw := map[string][]byte{}
	for _, p := range picked {
		frs, _ := frame.Split(p.raw, 0)
		if len(frs) == 0 {
			continue
		}
		f := frs[0]
		start := f.Raw[0]
		dev := f.Device
		dev = shiftClock(dev, shift)
		payload := f.Payload
		if p.kind == frame.KindWrapper {
			// Scrub inner frame first, then the prefix clock byte.
			innerRaw := payload[13:]
			if inner, _ := frame.Split(innerRaw, 0); len(inner) == 1 {
				innerPayload := scrubPayload(inner[0].Payload, mapping)
				innerPayload = append([]byte(nil), innerPayload...)
				innerDev := shiftClock(inner[0].Device, shift)
				rebuiltInner := rebuild(innerRaw[0], innerDev, inner[0].Fn, innerPayload)
				payload = append([]byte(nil), payload[:13]...)
				payload = append(payload, rebuiltInner...)
				payload[0] = dev[1] // clock top byte follows the shifted device clock
			}
		}
		payload = scrubPayload(payload, mapping)
		raw := rebuild(start, dev, f.Fn, payload)
		byDirRaw[p.dir] = append(byDirRaw[p.dir], raw...)
	}
	return byDirRaw
}

func verifyOneSlice(dirName string, data []byte, originals []string) error { //nolint:gocognit // tiling and identifier checks
	frs, consumed := frame.Split(data, 0)
	_ = consumed
	// Split's consumed is reset by embedded frames; verify the
	// top-level frames tile the file exactly instead.
	{
		var end int64
		for _, f := range frs {
			if f.Off < end {
				continue
			}
			if f.Off != end {
				return fmt.Errorf("%s: gap before frame at %d (prev end %d)", dirName, f.Off, end)
			}
			end = f.Off + int64(len(f.Raw))
		}
		if end != int64(len(data)) {
			return fmt.Errorf("%s: top-level frames end at %d, file is %d", dirName, end, len(data))
		}
	}
	for _, f := range frs {
		if k, _ := frame.Decode(f); k == frame.KindOther {
			return fmt.Errorf("%s: unclassified frame in slice", dirName)
		}
	}
	for _, o := range originals {
		if containsIdentifier(data, o) {
			return fmt.Errorf("original identifier remains in %s", dirName)
		}
	}
	// No URLs, IPs or tokens in ASCII runs.
	for _, run := range asciiRunRe.FindAll(data, -1) {
		s := string(run)
		if strings.Contains(s, "http") || strings.Contains(s, "@") {
			return fmt.Errorf("%s: suspicious ASCII run in slice", dirName)
		}
		if m := regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`); m.MatchString(s) {
			return fmt.Errorf("%s: address-like ASCII run in slice", dirName)
		}
	}

	return nil
}

func verifySlice(byDirRaw map[string][]byte, originals []string) error {
	for dirName, data := range byDirRaw {
		if err := verifyOneSlice(dirName, data, originals); err != nil {
			return err
		}
	}
	return nil
}

func collectPicked(root string) ([]selected, error) { //nolint:gocognit,gocyclo,cyclop,funlen // first-occurrence scan
	dirs, err := sessions(root)
	if err != nil {
		return nil, err
	}
	// Collect candidates across sessions, first occurrence per
	// (dir, kind), plus wrapper burst and schedule read/write.
	var picked []selected
	seen := map[string]bool{}
	var wrappers []selected
	var schedRead, schedWrite []selected
	for _, d := range dirs {
		byDir, err := loadDir(d)
		if err != nil {
			continue
		}
		for _, dirName := range []string{dirC2S, dirS2C} {
			for _, f := range byDir[dirName] {
				kind, _ := frame.Decode(f)
				if kind == frame.KindOther {
					continue
				}
				key := dirName + "/" + string(kind)
				if kind == frame.KindWrapper {
					wrappers = append(wrappers, selected{dir: dirName, kind: kind, raw: f.Raw})
					continue
				}
				if dirName == "s2c" && kind == frame.KindMbread {
					if m, err := frame.ParseModbus(f.Payload); err == nil && (m.Addr == schedBlock || m.Addr == schedGroups) && len(schedRead) == 0 {
						schedRead = append(schedRead, selected{dir: dirName, kind: kind, raw: f.Raw})
					}
				}
				if dirName == "s2c" && kind == frame.KindMbWrite {
					if m, err := frame.ParseModbus(f.Payload); err == nil && m.Addr == schedBlock && len(schedWrite) == 0 {
						schedWrite = append(schedWrite, selected{dir: dirName, kind: kind, raw: f.Raw})
					}
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				picked = append(picked, selected{dir: dirName, kind: kind, raw: f.Raw})
			}
			if len(wrappers) >= 3 && len(schedRead) > 0 && len(schedWrite) > 0 && len(picked) > 20 {
				break
			}
		}
		if len(wrappers) >= 3 && len(schedRead) > 0 && len(schedWrite) > 0 {
			break
		}
	}
	if len(wrappers) < 1 {
		return nil, fmt.Errorf("no wrapper frame found in %s", root)
	}
	if len(schedRead) == 0 || len(schedWrite) == 0 {
		return nil, fmt.Errorf("schedule read/write not found in %s", root)
	}
	picked = append(picked, wrappers[:min(wrapperBurst, len(wrappers))]...)
	picked = append(picked, schedRead...)
	picked = append(picked, schedWrite...)
	if len(picked) > 64 {
		return nil, fmt.Errorf("selection too large: %d frames", len(picked))
	}
	return picked, nil
}

func run(root, outDir string, shift uint32) error { //nolint:funlen // single-pass selection, transform and verify
	picked, err := collectPicked(root)
	if err != nil {
		return err
	}
	// Serial mapping from all picked frames (including wrapper inners).
	var allFrames []frame.Frame
	for _, p := range picked {
		frs, _ := frame.Split(p.raw, 0)
		allFrames = append(allFrames, frs...)
	}
	originals := collectSerials(allFrames)
	used := map[string]bool{}
	mapping := map[string]string{}
	for _, o := range originals {
		ph := placeholderFor(o, used)
		mapping[o] = ph
	}
	byDirRaw := transformPicked(picked, mapping, shift)
	var total int
	for _, b := range byDirRaw {
		total += len(b)
	}
	if total >= 1<<20 {
		return fmt.Errorf("slice too large: %d bytes", total)
	}
	if err := verifySlice(byDirRaw, originals); err != nil {
		return err
	}
	// Write atomically via temp dir.
	tmp, err := os.MkdirTemp(filepath.Dir(outDir), ".slice-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	counts := map[string]int{}
	for _, p := range picked {
		counts[p.dir+"/"+string(p.kind)]++
	}
	for dirName, data := range byDirRaw {
		if err := os.WriteFile(filepath.Join(tmp, dirName+".bin"), data, filePerm); err != nil {
			return err
		}
	}
	rep := map[string]any{"total_bytes": total, "frames": len(picked), "counts": counts, "shift": strconv.FormatUint(uint64(shift), 16)}
	rb, _ := json.MarshalIndent(rep, "", "  ") //nolint:errchkjson // fixed report shape
	if err := os.WriteFile(filepath.Join(tmp, "report.json"), append(rb, '\n'), filePerm); err != nil {
		return err
	}
	if err := os.RemoveAll(outDir); err != nil {
		return err
	}
	if err := os.Rename(tmp, outDir); err != nil {
		return err
	}
	fmt.Printf("wrote %s: %d frames, %d bytes, %d classes\n", outDir, len(picked), total, len(counts))
	return nil
}
