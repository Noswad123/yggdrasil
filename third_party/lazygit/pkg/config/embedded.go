package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// NewEmbeddedConfig uses only the host's explicit namespace. It never discovers
// legacy lazygit files or consults CONFIG_DIR or LG_* overrides.
func NewEmbeddedConfig(configDir, stateDir, tempDir, version string) (*AppConfig, error) {
	for _, dir := range []string{configDir, stateDir, tempDir} {
		if !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("embedded configuration requires absolute directories: %q", dir)
		}
	}
	for _, dir := range []string{configDir, stateDir, tempDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	files := []*ConfigFile{{Path: filepath.Join(configDir, ConfigFilename), Policy: ConfigFilePolicyCreateIfMissing}}
	c := &AppConfig{
		embedded:               true,
		name:                   "ygg",
		version:                version,
		globalUserConfigFiles:  files,
		userConfigFiles:        files,
		userConfigDir:          configDir,
		tempDir:                tempDir,
		appStatePath:           filepath.Join(stateDir, stateFileName),
		githubPullRequestCache: newGithubPullRequestCache(filepath.Join(stateDir, githubPullRequestsCacheFileName)),
	}
	var err error
	c.userConfig, err = c.loadConfig(files, false)
	if err != nil {
		return nil, err
	}
	c.githubPullRequestCache.load()
	return c, nil
}

func (c *AppConfig) loadConfig(files []*ConfigFile, initialized bool) (*UserConfig, error) {
	if !c.embedded {
		return loadUserConfigWithDefaults(files, initialized)
	}
	userConfig, err := loadUserConfig(files, GetDefaultConfigForPlatform(runtime.GOOS), initialized)
	if err != nil {
		return nil, err
	}
	// Host policy is reapplied after every load, not user-overridable defaults.
	userConfig.Git.AutoFetch = false
	userConfig.Git.AutoForwardBranches = "none"
	userConfig.Git.AutoStageResolvedConflicts = false
	userConfig.Update.Method = "never"
	userConfig.Update.Days = 0
	userConfig.DisableStartupPopups = true
	userConfig.Gui.ShowRandomTip = false
	return userConfig, nil
}
