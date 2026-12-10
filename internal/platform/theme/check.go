package theme

import (
	"fmt"
	"io"
)

// Check renders every contract page in every locale on fixtures and returns all problems.
func Check(e *Engine) []error {
	var errs []error
	for _, page := range ContractPages {
		for _, loc := range e.Locales() {
			vm, err := e.Fixture(page, loc)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if err := e.Render(io.Discard, page, loc, vm); err != nil {
				errs = append(errs, fmt.Errorf("check %s [%s]: %w", page, loc, err))
			}
		}
	}
	return errs
}
