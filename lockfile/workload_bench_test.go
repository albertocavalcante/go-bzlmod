package lockfile

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkLockfileRegistryHashes(b *testing.B) {
	for _, count := range []int{128, 1024, 4096} {
		fixture := New()
		hash := strings.Repeat("a", 64)
		for i := range count {
			path := fmt.Sprintf("https://registry.example/modules/dep_%04d/1.0.0/MODULE.bazel", i)
			fixture.RegistryFileHashes[path] = &hash
		}
		data, err := fixture.Marshal()
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("parse/hashes=%d", count), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			var parsed *Lockfile
			for b.Loop() {
				var err error
				parsed, err = Parse(data)
				if err != nil {
					b.Fatal(err)
				}
			}
			if len(parsed.RegistryFileHashes) != count {
				b.Fatalf("parsed %d hashes, want %d", len(parsed.RegistryFileHashes), count)
			}
		})
		b.Run(fmt.Sprintf("marshal/hashes=%d", count), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			var encoded []byte
			for b.Loop() {
				var err error
				encoded, err = fixture.Marshal()
				if err != nil {
					b.Fatal(err)
				}
			}
			if string(encoded) != string(data) {
				b.Fatal("lockfile serialization changed")
			}
		})
	}
}
