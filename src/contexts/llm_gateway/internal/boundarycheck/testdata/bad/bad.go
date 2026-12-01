// Package bad is a deliberately illegal fixture: the llm_gateway context must
// not import billing/internal. boundarycheck builds it and expects a compile
// error. The testdata directory keeps it out of ./... builds.
package bad

import _ "llm-inference-gateway/src/contexts/billing/internal/ledger"
