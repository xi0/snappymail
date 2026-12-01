package contacts

// The name/address pairs of a contact document, the caldav participant source
// (Addresses()). The jCard is what Contact.JSON() hands to a plugin.

import "testing"

func TestAddresses(t *testing.T) {
	card, err := parseJCard(`["vcard",[` +
		`["version",{},"text","4.0"],` +
		`["fn",{},"text","Alice Example"],` +
		`["email",{"type":["HOME"]},"text","alice@example.com"],` +
		`["email",{},"text","a2@example.com"]]]`)
	if nil != err {
		t.Fatalf("parseJCard: %v", err)
	}

	addresses := Addresses((&Contact{Card: card}).JSON())

	if 2 != len(addresses) {
		t.Fatalf("Addresses() = %#v, want the two e-mail addresses", addresses)
	}
	if "Alice Example" != addresses[0].Name || "alice@example.com" != addresses[0].Email {
		t.Errorf("addresses[0] = %#v", addresses[0])
	}
	if "a2@example.com" != addresses[1].Email {
		t.Errorf("addresses[1] = %#v", addresses[1])
	}

	// Without FN the N parts are joined as "first last" (PHP's
	// array_filter([$aN[1], $aN[0]]) order).
	card, err = parseJCard(`["vcard",[` +
		`["version",{},"text","4.0"],` +
		`["n",{},"text",["Doe","Jane","","",""]],` +
		`["email",{},"text","jane@example.com"]]]`)
	if nil != err {
		t.Fatalf("parseJCard: %v", err)
	}
	if addresses := Addresses((&Contact{Card: card}).JSON()); 1 != len(addresses) || "Jane Doe" != addresses[0].Name {
		t.Errorf("Addresses(N fallback) = %#v", addresses)
	}

	// A document without a usable jCard yields no addresses.
	if addresses := Addresses(map[string]any{"jCard": "nonsense"}); 0 != len(addresses) {
		t.Errorf("Addresses(broken jCard) = %#v", addresses)
	}
	if addresses := Addresses("not a document"); 0 != len(addresses) {
		t.Errorf("Addresses(string) = %#v", addresses)
	}
}
