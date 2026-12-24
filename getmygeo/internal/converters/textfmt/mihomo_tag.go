//go:build mihomo

package textfmt

// MihomoTagEnabled reports whether the binary was compiled with -tags mihomo.
// When go.yaml.in/yaml/v3 is added to go.mod, full YAML AST decoding can be
// wired here without expanding default builds.
const MihomoTagEnabled = true
