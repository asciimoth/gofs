package fssupport

// Caller-provided unwrap methods expose a stable chain to Classify.
type SingleUnwrapper interface {
	// @ ensures typeOf(cause) == type[*OpError] ==> acc(readableBoundary(cause), _)
	Unwrap() (cause error)
}

type MultiUnwrapper interface {
	// @ ensures len(causes) == 1 ==> acc(&causes[0], _) && (typeOf(causes[0]) == type[*OpError] ==> acc(readableBoundary(causes[0]), _))
	Unwrap() (causes []error)
}

// Stop at an explicit operation boundary. Multiple independent causes cannot
// establish a single outcome for the operation.
//
// @ requires typeOf(err) == type[*OpError] ==> acc(readableBoundary(err), _)
// @ ensures typeOf(leaf) == type[*OpError] ==> acc(readableBoundary(leaf), _)
// @ ensures old(err) == nil ==> leaf == nil
// @ ensures typeOf(old(err)) == type[*OpError] ==> leaf == old(err)
func SingleCause[Boundary error](err error) (leaf error) {
	// @ ghost initial := err
	// @ invariant typeOf(err) == type[*OpError] ==> acc(readableBoundary(err), _)
	// @ invariant initial == nil ==> err == nil
	// @ invariant typeOf(initial) == type[*OpError] ==> err == initial
	for {
		if _, ok := err.(Boundary); ok {
			return err
		}
		wrapper, joined := ErrorWrappers(err)
		if wrapper != nil {
			err = wrapper.Unwrap()
		} else if joined != nil {
			causes := joined.Unwrap()
			if len(causes) != 1 {
				return nil
			}
			err = causes[0]
		} else {
			return err
		}
	}
}
