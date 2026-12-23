package send

import "yggdrasil/internal/handoff/start"

// LoadTransportConfig acquires one explicit closed transport file without
// constructing a peer or inspecting executables. It creates no directories.
func LoadTransportConfig(filename string, profile start.Profile) (Config, error) {
	if err := profile.Validate(); err != nil {
		return Config{}, ErrConfig
	}
	name, err := absolute(filename)
	if err != nil {
		return Config{}, err
	}
	data, err := readExternal(name, MaxConfigBytes, profileRoots(profile))
	if err != nil {
		return Config{}, err
	}
	var c Config
	if !complete(data, &c) {
		return Config{}, ErrConfig
	}
	if err := c.Validate(profile); err != nil {
		return Config{}, err
	}
	if !external(name, protectedRoots(Inputs{Profile: profile, Transport: c})) {
		return Config{}, ErrFile
	}
	return c, nil
}
