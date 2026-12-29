package module

import (
	"bytes"
	"compress/gzip"
)

// Packed is a first script made small. The system of a new server opens it by
// itself.
func Packed(script string) []byte {
	var out bytes.Buffer
	z, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
	_, _ = z.Write([]byte(script))
	_ = z.Close()
	return out.Bytes()
}
