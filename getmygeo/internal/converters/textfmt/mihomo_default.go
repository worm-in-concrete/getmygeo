//go:build !mihomo

package textfmt

// MihomoTagEnabled reports whether the binary was compiled with -tags mihomo.
// Pure-stdlib YAML payload support is always available regardless of this tag;
// full go.yaml.in/yaml/v3 / zstd integration plugs into the mihomo-tagged file.
const MihomoTagEnabled = false
