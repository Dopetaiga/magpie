package redact

import (
	"runtime"
	"strconv"
	"strings"
	"testing"
)

var turnCandidateProtocols = []struct {
	name string
}{
	{name: "assistant"},
	{name: "model"},
}

func turnCandidateBody(protocol string, signed bool, textBlocks int) []byte {
	blocks := make([]string, 0, textBlocks+2)
	for range textBlocks {
		if protocol == "assistant" {
			blocks = append(blocks, `{"type":"text","text":"ordinary text"}`)
		} else {
			blocks = append(blocks, `{"text":"ordinary text"}`)
		}
	}
	if protocol == "assistant" {
		blocks = append(blocks, `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"`+pngHead+`"}}`)
		if signed {
			blocks = append(blocks, `{"type":"thinking","thinking":"reply","signature":"sig"}`)
		}
		return []byte(`{"messages":[{"role":"assistant","content":[` + strings.Join(blocks, ",") + `]}]}`)
	}
	blocks = append(blocks, `{"inlineData":{"mimeType":"image/png","data":"`+pngHead+`"}}`)
	if signed {
		blocks = append(blocks, `{"thoughtSignature":"sig","text":"reply"}`)
	}
	return []byte(`{"contents":[{"role":"model","parts":[` + strings.Join(blocks, ",") + `]}]}`)
}

func TestScanDoesNotCollectUnusedTurnFields(t *testing.T) {
	if raceOn {
		t.Skip("allocation counts include race detector overhead")
	}

	for _, protocol := range turnCandidateProtocols {
		for _, signed := range []bool{false, true} {
			name := protocol.name + "/unsigned"
			if signed {
				name = protocol.name + "/signed"
			}
			t.Run(name, func(t *testing.T) {
				small := turnCandidateBody(protocol.name, signed, 1)
				large := turnCandidateBody(protocol.name, signed, 64)
				for _, body := range [][]byte{small, large} {
					if got := Images(body); len(got) != 1 {
						t.Fatalf("Images found %d images, want 1", len(got))
					}
				}

				allocs := func(body []byte, images bool) float64 {
					return testing.AllocsPerRun(20, func() {
						if images {
							got := Images(body)
							if len(got) != 1 {
								panic("Images lost the inline image")
							}
							runtime.KeepAlive(got)
							return
						}
						got, _, _ := scan(body)
						runtime.KeepAlive(got)
					})
				}
				for _, path := range []struct {
					name   string
					images bool
				}{
					{name: "scan"},
					{name: "Images", images: true},
				} {
					shortAllocs := allocs(small, path.images)
					longAllocs := allocs(large, path.images)
					if longAllocs > shortAllocs+1 {
						t.Errorf("%s allocated more as adjacent text blocks grew: 1 block %.0f allocs, 64 blocks %.0f allocs", path.name, shortAllocs, longAllocs)
					}
				}
			})
		}
	}
}

func BenchmarkScanTurnCandidates(b *testing.B) {
	benchmarkTurnCandidates(b, func(body []byte) {
		got, _, _ := scan(body)
		runtime.KeepAlive(got)
	})
}

func BenchmarkImagesTurnCandidates(b *testing.B) {
	benchmarkTurnCandidates(b, func(body []byte) {
		got := Images(body)
		runtime.KeepAlive(got)
	})
}

func benchmarkTurnCandidates(b *testing.B, run func([]byte)) {
	for _, protocol := range turnCandidateProtocols {
		for _, signed := range []bool{false, true} {
			state := "unsigned"
			if signed {
				state = "signed"
			}
			for _, textBlocks := range []int{1, 64} {
				name := protocol.name + "/" + state + "/" + strconv.Itoa(textBlocks)
				body := turnCandidateBody(protocol.name, signed, textBlocks)
				b.Run(name, func(b *testing.B) {
					b.SetBytes(int64(len(body)))
					b.ReportAllocs()
					for b.Loop() {
						run(body)
					}
				})
			}
		}
	}
}
