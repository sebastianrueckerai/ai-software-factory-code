package policy

import "strings"

// AliasOf is model without its opencode provider prefix.
func AliasOf(model string) string {
	if _, alias, ok := strings.Cut(model, "/"); ok {
		return alias
	}
	return model
}

// OnAlias is alias under model's opencode provider, alias alone for a
// model without one.
func OnAlias(model, alias string) string {
	if provider, _, ok := strings.Cut(model, "/"); ok {
		return provider + "/" + alias
	}
	return alias
}
