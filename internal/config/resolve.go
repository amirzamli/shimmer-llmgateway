package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// UnknownAliasError reports a prefixed model naming an unknown or disabled alias.
type UnknownAliasError struct {
	Alias   string
	Aliases []string
}

func (e *UnknownAliasError) Error() string {
	return fmt.Sprintf("unknown alias %q; available aliases: %s", e.Alias, strings.Join(e.Aliases, ", "))
}

// UnknownModelError reports that no enabled instance lists or maps the model.
type UnknownModelError struct {
	Model string
}

func (e *UnknownModelError) Error() string {
	return fmt.Sprintf("unknown model %q", e.Model)
}

// routingOrder returns instances ordered for unprefixed resolution: explicit
// positive Priority ascending first, then remaining instances in config order.
func (c *Config) routingOrder() []*Instance {
	out := make([]*Instance, len(c.Instances))
	copy(out, c.Instances)
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := out[i].Priority, out[j].Priority
		switch {
		case pi > 0 && pj > 0:
			return pi < pj
		case pi > 0:
			return true
		default:
			return false
		}
	})
	return out
}

// Resolve routes a client model string to an enabled instance and concrete model.
// Prefixed "alias/model" routes to that alias; unprefixed models check
// settings.default_alias first, then enabled instances in routingOrder (with
// model_aliases taking precedence over literal model lists).
func (c *Config) Resolve(model string) (*Instance, string, error) {
	if i := strings.IndexByte(model, '/'); i >= 0 {
		alias, rest := model[:i], model[i+1:]
		inst, ok := c.instancesByAlias[alias]
		if !ok || inst.Disabled {
			return nil, "", &UnknownAliasError{Alias: alias, Aliases: c.AliasList()}
		}
		if mapped, ok := inst.ModelAliases[rest]; ok {
			return inst, mapped, nil
		}
		return inst, rest, nil
	}

	if c.Settings.DefaultAlias != "" {
		if inst, ok := c.instancesByAlias[c.Settings.DefaultAlias]; ok && !inst.Disabled {
			if mapped, ok := inst.ModelAliases[model]; ok {
				return inst, mapped, nil
			}
		}
	}
	ordered := c.routingOrder()
	for _, inst := range ordered {
		if !inst.Disabled {
			if mapped, ok := inst.ModelAliases[model]; ok {
				return inst, mapped, nil
			}
		}
	}
	if c.Settings.DefaultAlias != "" {
		if inst, ok := c.instancesByAlias[c.Settings.DefaultAlias]; ok && !inst.Disabled && slices.Contains(inst.EffectiveModels(c), model) {
			return inst, model, nil
		}
	}
	for _, inst := range ordered {
		if !inst.Disabled && slices.Contains(inst.EffectiveModels(c), model) {
			return inst, model, nil
		}
	}
	return nil, "", &UnknownModelError{Model: model}
}

// AliasModelIDs returns deduped model-alias IDs (unprefixed and "alias/key")
// across enabled instances in routing order.
func (c *Config) AliasModelIDs() []string {
	var out []string
	seenUnprefixed := map[string]bool{}
	seenAliased := map[string]bool{}
	for _, inst := range c.routingOrder() {
		if inst.Disabled {
			continue
		}
		keys := make([]string, 0, len(inst.ModelAliases))
		for key := range inst.ModelAliases {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if !seenUnprefixed[key] {
				seenUnprefixed[key] = true
				out = append(out, key)
			}
			id := inst.Alias + "/" + key
			if !seenAliased[id] {
				seenAliased[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}
