package audit

import (
	"errors"
	"regexp"
)

// The form of customer_id (record 0049 of truvity/audit), held here because the emitter does not export its check. The
// audit writer refuses a usage event whose customer is not of it, so a wrong one is refused when the process starts.
var (
	customerForm = regexp.MustCompile(`^[A-Za-z0-9._:+=@~*-]{1,128}$`)
	// customerAddress is a value with an "@" between two non-empty parts: an address is personal data.
	customerAddress = regexp.MustCompile(`[^@\s]+@[^@\s]+`)
	// customerPseudonym is the shape of a pseudonym, which a usage event never carries.
	customerPseudonym = regexp.MustCompile(`p1\.[0-9]{6}\.[A-Za-z0-9_-]{22}`)
)

// checkCustomer refuses a customer that is not of the form. The error never holds the value: it may be somebody's e-mail
// address.
func checkCustomer(customer string) error {
	if !customerForm.MatchString(customer) || customerAddress.MatchString(customer) || customerPseudonym.MatchString(customer) {
		return errors.New("audit: audit.customer has the wrong form: it must be 1 to 128 characters of " +
			"A-Z a-z 0-9 . _ : + = @ ~ * -, with no '/', and neither an e-mail address nor a pseudonym")
	}
	return nil
}
