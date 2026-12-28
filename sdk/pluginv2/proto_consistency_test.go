package pluginv2

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// R-G09: the runtime uses hand-written structs with JSON tags as the source of
// truth for the gRPC JSON codec (no generated .pb.go). This test parses
// proto/yijie/plugin/v2/plugin.proto and fails on any field drift (missing on
// either side) between proto messages and SDK struct JSON tags.
func TestProtoAndSDKMessageFieldsMatch(t *testing.T) {
	protoPath := filepath.Join("..", "..", "proto", "yijie", "plugin", "v2", "plugin.proto")
	raw, err := os.ReadFile(protoPath)
	if err != nil {
		t.Fatalf("read proto: %v", err)
	}
	src := stripProtoComments(string(raw))

	msgRe := regexp.MustCompile(`(?s)message\s+([A-Za-z0-9_]+)\s*\{(.*?)\}`)
	fieldRe := regexp.MustCompile(`(?m)^\s*(?:repeated\s+)?(?:map\s*<[^>]+>|[A-Za-z0-9_.]+)\s+([a-z0-9_]+)\s*=\s*\d+\s*;`)
	protoFields := make(map[string]map[string]bool)
	for _, m := range msgRe.FindAllStringSubmatch(src, -1) {
		name := m[1]
		fields := make(map[string]bool)
		for _, fm := range fieldRe.FindAllStringSubmatch(m[2], -1) {
			fields[fm[1]] = true
		}
		protoFields[name] = fields
	}
	if len(protoFields) == 0 {
		t.Fatalf("failed to parse any proto messages from %s", protoPath)
	}

	sdkTypes := messageTypeRegistry()
	for msgName, fields := range protoFields {
		rt, ok := sdkTypes[msgName]
		if !ok {
			t.Errorf("proto message %s has no SDK struct counterpart", msgName)
			continue
		}
		sdkTags := jsonTagsOf(rt)
		for f := range fields {
			if !sdkTags[f] {
				t.Errorf("proto message %s field %q missing from SDK struct %s json tags", msgName, f, rt.Name())
			}
		}
		for tag := range sdkTags {
			if !fields[tag] {
				t.Errorf("SDK struct %s json tag %q missing from proto message %s", rt.Name(), tag, msgName)
			}
		}
	}
	for name := range sdkTypes {
		if _, ok := protoFields[name]; !ok {
			t.Errorf("SDK struct %s has no proto message %s", name, name)
		}
	}
}

func stripProtoComments(src string) string {
	lines := strings.Split(src, "\n")
	for i, line := range lines {
		if idx := strings.Index(line, "//"); idx >= 0 {
			lines[i] = line[:idx]
		}
	}
	return strings.Join(lines, "\n")
}

func jsonTagsOf(rt reflect.Type) map[string]bool {
	out := make(map[string]bool)
	for i := 0; i < rt.NumField(); i++ {
		tag := rt.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name != "" {
			out[name] = true
		}
	}
	return out
}

func messageTypeRegistry() map[string]reflect.Type {
	types := []any{
		CanonicalKeys{}, TechProfile{},
		HandshakeRequest{}, HandshakeResponse{}, HealthRequest{}, HealthResponse{},
		QRAuthStartRequest{}, QRAuthStartResponse{}, QRAuthPollRequest{}, QRAuthPollResponse{},
		WorkCandidate{}, EpisodeSummary{}, SearchCatalogRequest{}, SearchCatalogResponse{},
		GetWorkDetailRequest{}, GetWorkDetailResponse{}, ListFeedRequest{}, ListFeedResponse{},
		StorageEntry{}, ListDirRequest{}, ListDirResponse{}, WatchChangesRequest{}, StorageChange{},
		WatchChangesResponse{}, ResolveStreamRequest{}, ResolveStreamResponse{},
		EpisodeRange{}, ResolveCandidatesRequest{}, ResourceCandidate{}, ResolveCandidatesResponse{},
		SubmitTransferRequest{}, SubmitTransferResponse{}, GetTransferStatusRequest{},
		BoundArtifact{}, GetTransferStatusResponse{}, CancelTransferRequest{}, CancelTransferResponse{},
	}
	out := make(map[string]reflect.Type, len(types))
	for _, v := range types {
		rt := reflect.TypeOf(v)
		out[rt.Name()] = rt
	}
	return out
}

// TestProtoMessageCoverage sanity-checks that every SDK message type appears in the
// proto file (guards against silently adding a struct without updating the contract).
func TestProtoMessageNamesSorted(t *testing.T) {
	names := make([]string, 0)
	for name := range messageTypeRegistry() {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) < 30 {
		t.Fatalf("unexpectedly small message registry: %d", len(names))
	}
	protoPath := filepath.Join("..", "..", "proto", "yijie", "plugin", "v2", "plugin.proto")
	raw, err := os.ReadFile(protoPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if !strings.Contains(string(raw), "message "+n) {
			t.Errorf("proto missing message %s", n)
		}
	}
}
