package adapter

import (
	"encoding/json"
	"fmt"
	"testing"

	"orchids-api/internal/testutil"
)

func TestToolBlockIndexesSurviveFastAndSlowConversion(t *testing.T) {
	for _, index := range []int{0, 1, 4, 12} {
		for _, event := range []string{"content_block_start", "content_block_delta"} {
			var data string
			if event == "content_block_start" {
				data = fmt.Sprintf(`{"index":%d,"content_block":{"type":"tool_use","id":"call_%d","name":"echo"}}`, index, index)
			} else {
				data = fmt.Sprintf(`{"index":%d,"delta":{"type":"input_json_delta","partial_json":"{}"}}`, index)
			}
			for _, convert := range []func([]byte, string, int64, string, []byte) ([]byte, bool){appendOpenAIChunkSlow, appendOpenAIChunkFast} {
				wire, ok := convert(nil, "msg", 1, event, []byte(data))
				testutil.Falsef(t, !ok, "conversion rejected index %d", index)
				var chunk openAIChunk
				testutil.NoError(t, json.Unmarshal(wire, &chunk))
				testutil.Falsef(t, chunk.Choices[0].Delta.ToolCalls[0].Index != index, "tool index lost: %s", wire)
			}
		}
	}
}
