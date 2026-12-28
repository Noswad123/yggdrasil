package logs

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImportDoesNotOpenLegacyLog(t *testing.T) {
	if os.Getenv("YGG_TEST_LOG_IMPORT_CHILD") == "1" {
		assert.Nil(t, Global)
		return
	}
	path := filepath.Join(t.TempDir(), "legacy.log")
	executable, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.Command(executable, "-test.run=^TestImportDoesNotOpenLegacyLog$")
	cmd.Env = append(os.Environ(), "YGG_TEST_LOG_IMPORT_CHILD=1", "LAZYGIT_LOG_PATH="+path)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err))
}
