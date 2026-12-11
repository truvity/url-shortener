package models

// CustomerLimitTable is the table of the customers' quota limits, in the main
// database. It is not a gorm model: quota reads and writes it through its own
// Limits interface (see internal/business/admission), and the migration makes
// it with plain DDL.
const CustomerLimitTable = "urls.customer_limits"
