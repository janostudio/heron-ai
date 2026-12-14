package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A prose response that quotes a placeholder used to be reported through a
// fragment the parser sliced out of it ("invalid character 'r' looking for
// beginning of object key string"), which reads like a typo in JSON the model
// never wrote. The error has to describe the response itself.
func TestParseJSONDocumentReportsTheResponseItself(t *testing.T) {
	_, err := parseJSONDocument("已按新证据重派 coding，配置引用 ${records.ChangeSet.Data.reply} 已核实")
	require.Error(t, err)
	require.Contains(t, err.Error(), "已按新证据重派 coding")
	require.NotContains(t, err.Error(), "object key string")
}
