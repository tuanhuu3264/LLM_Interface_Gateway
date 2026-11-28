// Package ledger will hold the double-entry ledger (accounts, transactions,
// entries) of the billing context. It is OWNER CORE and arrives in M3.
//
// It lives under billing/internal so the llm_gateway context cannot import it;
// the two contexts talk only through billing/ports.
package ledger
