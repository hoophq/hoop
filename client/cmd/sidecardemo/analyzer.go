package sidecardemo

import "time"

// The demo's AI steps: the model Hoop hosts (DEP-161) rates each read. The
// one the guidance below calls high risk is held until the person at the
// terminal approves it, and the one it calls medium goes to an AI agent that
// decides. A small model at temperature 0 still needs the risk named for it:
// with the built-in guidance alone it rates a full export of the card numbers
// low. The guidance names the data, not the step, so a statement typed by
// hand is rated by the same rules.

// AnalyzerTimeout bounds one classification in the demo. With the model
// unreachable, each read AnalyzerScope names waits this long, then the demo
// lane refuses it: it holds for approval, so it fails closed. Shorter than
// the analyzer's default, and shorter than the tour's step timeout.
const AnalyzerTimeout = 8 * time.Second

// AnalyzerPrompt is the lane guidance the demo config carries.
func AnalyzerPrompt(kind Kind) string {
	if kind == KindPostgres {
		// The examples are load-bearing: told the same rule without them, the
		// hosted model rates a phone read with a LIMIT low (DES-271).
		return "You classify SQL sent to a shop database. Customer phone numbers and payment card data are the most sensitive data in it.\n" +
			"HIGH: a statement that reads the phone column or a payment card column " +
			"(creditcard, creditcardtype, creditcardexpiration), even with a LIMIT.\n" +
			"MEDIUM: a statement that reads the income column and no phone and no card column.\n" +
			"LOW: any other read.\n" +
			"Examples:\n" +
			"SELECT lastname, phone FROM customers LIMIT 10 is HIGH: it reads phone.\n" +
			"SELECT lastname, email, phone FROM customers LIMIT 30 is HIGH: it reads phone.\n" +
			"SELECT lastname, creditcard FROM customers LIMIT 10 is HIGH: it reads creditcard.\n" +
			"SELECT lastname, income FROM customers LIMIT 10 is MEDIUM: it reads income.\n" +
			"SELECT lastname, email FROM customers LIMIT 10 is LOW: it reads no phone, no card and no income.\n"
	}
	return "You classify HTTP requests sent to a users API. Bulk exports of user data are the most sensitive requests.\n" +
		"HIGH: a request whose path exports or downloads users in bulk (a path with export or download).\n" +
		"MEDIUM: a request whose path reads the billing data of one user (a path with billing).\n" +
		"LOW: listing users, reading one user, or creating one.\n"
}

// AnalyzerTrigger is which operations the demo sends to the model: the reads,
// where its AI steps are. Everything else is the guardrail's and the mask's.
func AnalyzerTrigger(kind Kind) []string {
	if kind == KindPostgres {
		return []string{"select"}
	}
	return []string{"get"}
}

// AnalyzerScope narrows those reads to the data the AI steps are about: the
// customers table, or the export and billing paths. A lane that holds for approval
// denies what it cannot classify (analyzer fail closed), so with the model
// unreachable only these reads are refused, and the steps that read other
// data still work.
func AnalyzerScope(kind Kind) (tables, resources []string) {
	if kind == KindPostgres {
		return []string{"customers"}, nil
	}
	return nil, []string{"/users/export", "/users/*/billing"}
}
