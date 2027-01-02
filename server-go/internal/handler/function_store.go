package handler

import "github.com/excalibase/provisioning-poc/internal/edgefn"

// Store is where this handler keeps functions.
func (h *FunctionHandler) Store() edgefn.Store { return h.store }
