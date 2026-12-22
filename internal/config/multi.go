package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ParseNetworkMap parses "mainnet=value,testnet=value" into a map keyed by
// network. It is used by multi-network serve for --db and --rpc-url. Values
// must not contain commas.
func ParseNetworkMap(value string) (map[string]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, fmt.Errorf("empty network assignment")
	}
	out := make(map[string]string, 2)
	for _, part := range strings.Split(value, ",") {
		name, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return nil, fmt.Errorf("entry %q: want network=value", part)
		}
		name, v = strings.TrimSpace(name), strings.TrimSpace(v)
		if _, err := NetworkByName(name); err != nil {
			return nil, err
		}
		if v == "" {
			return nil, fmt.Errorf("network %s: empty value", name)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("network %s named more than once", name)
		}
		out[name] = v
	}
	return out, nil
}

// ParseNetworkRateLimits parses serve's --network-rate-limit,
// "mainnet=60,testnet=600": requests per minute per peer IP for each named
// network, 0 turning limiting off for it. One process serving a public
// mainnet API next to a testnet API needs a limit for each. An empty value
// sets no override, so every network keeps the global --rate-limit.
func ParseNetworkRateLimits(value string) (map[string]int, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	raw, err := ParseNetworkMap(value)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(raw))
	for _, name := range sortedKeys(raw) {
		n, err := strconv.Atoi(raw[name])
		if err != nil || n < 0 {
			return nil, fmt.Errorf("network %s: rate limit %q must be a non-negative integer", name, raw[name])
		}
		out[name] = n
	}
	return out, nil
}

// IsNetworkMap reports whether a flag value uses network=value syntax.
func IsNetworkMap(value string) bool {
	return strings.Contains(value, "=")
}

// sortedKeys returns m's keys in order, so errors name networks
// deterministically.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
