package audit

import (
	"errors"

	"github.com/truvity/audit/emitter"
)

// checkCustomer refuses a customer that is not of the form of customer_id (record 0049 of truvity/audit), by the
// emitter's own check, so a wrong one is refused when the process starts. The error never holds the value: it may be
// somebody's e-mail address.
func checkCustomer(customer string) error {
	if !emitter.ValidCustomerID(customer) {
		return errors.New("audit: audit.customer has the wrong form: it must be 1 to 128 characters of " +
			"A-Z a-z 0-9 . _ : + = @ ~ * -, with no '/', and neither an e-mail address nor a pseudonym")
	}
	return nil
}
