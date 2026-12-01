package contacts

// The name/e-mail pairs of a contact, the shape the caldav plugin's participant
// picker consumes. The PHP plugin walks the vCard of every contact returned by
// Providers\AddressBook::GetContacts() and reads FN (or the N parts) plus every
// EMAIL value, which is what Addresses() reproduces on the jCard the sqlite
// store hands out.

import "strings"

// Address is one name/address pair of a contact.
type Address struct {
	// Name is the display name ("fn", else "first last" from "n").
	Name string
	// Email is the e-mail value of one EMAIL property, "mailto:" removed.
	Email string
}

// Addresses is the contact loop of CaldavPlugin::DoGetContacts(): the display
// name and every e-mail address of a Contact::jsonSerialize() document.
//
// The document is the {"@Object","id","readOnly","jCard"} map of Contact.JSON();
// a document without a parseable jCard yields no addresses, exactly like the
// `if (!$oVCard) continue;` guard of the PHP method.
func Addresses(document any) []Address {
	fields, ok := document.(map[string]any)
	if !ok {
		return nil
	}

	card, err := parseJCard(fields["jCard"])
	if nil != err || nil == card {
		return nil
	}

	name := strings.TrimSpace(card.FN())
	if "" == name && nil != card.first("n") {
		// PHP: implode(' ', array_filter([$aN[1] ?? '', $aN[0] ?? '']))
		parts := card.NParts()
		values := make([]string, 0, 2)
		for _, part := range []string{parts[1], parts[0]} {
			if part = strings.TrimSpace(part); "" != part {
				values = append(values, part)
			}
		}
		name = strings.TrimSpace(strings.Join(values, " "))
	}

	emails := card.values("email")
	result := make([]Address, 0, len(emails))
	for _, email := range emails {
		email = strings.TrimSpace(email)
		if "" == email {
			continue
		}
		result = append(result, Address{Name: name, Email: email})
	}

	return result
}
