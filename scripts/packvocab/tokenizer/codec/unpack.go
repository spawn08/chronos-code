// Package codec is compiled alongside the tokenizer by the build overlay.
package codec

// Unpack runs inside the vocabulary's existing sync.Once initializer. Map
// keys point into the embedded string, with no copying or decompression.
func Unpack(data string, count int) map[string]uint {
	v := make(map[string]uint, count)
	for rank := uint(0); len(data) > 0; rank++ {
		n := int(data[0])
		if n != 0 { // Reserved ranks have no token.
			v[data[1:1+n]] = rank
		}
		data = data[1+n:]
	}
	return v
}
