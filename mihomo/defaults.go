package mihomo

import (
	"maps"
	"slices"
)

// Clash Verge's core and DNS defaults, applied only where the source profile
// is silent. allow-lan, bind-address, the controller, tun, and listeners are
// not here: Verge exposes the proxy to the LAN and this application does not.
// Clash Verge's generated config sets no dns.fake-ip-range6, so none is added.
var (
	topLevelDefaults    = map[string]any{"ipv6": true, "unified-delay": true}
	profileDefaults     = map[string]any{"store-selected": true}
	dnsDefaults         = map[string]any{"prefer-h3": true, "use-system-hosts": true, "ipv6": true}
	fakeIPFilterDefault = []string{"*.lan", "*.local", "*.arpa", "time.*.com", "ntp.*.com", "+.market.xiaomi.com", "localhost.ptlogin2.qq.com", "*.msftncsi.com", "www.msftconnecttest.com"}
)

func setMissing(target map[string]any, defaults map[string]any) {
	for key, value := range defaults {
		if _, ok := target[key]; !ok {
			target[key] = value
		}
	}
}

// applyVergeDefaults runs after renderDNS so TUN DNS sees the source values.
// It adds no dns section of its own.
func applyVergeDefaults(document map[string]any, tunEnabled bool) {
	setMissing(document, topLevelDefaults)
	switch profile := document["profile"].(type) {
	case nil:
		document["profile"] = maps.Clone(profileDefaults)
	case map[string]any:
		setMissing(profile, profileDefaults)
	}
	// TUN owns its DNS section; it gets no Verge defaults.
	dns, ok := document["dns"].(map[string]any)
	if !ok || tunEnabled {
		return
	}
	setMissing(dns, dnsDefaults)
	if _, set := dns["fake-ip-filter"]; !set {
		dns["fake-ip-filter"] = slices.Clone(fakeIPFilterDefault)
	}
}
