package main

func Example() {
	if err := run(); err != nil {
		panic(err)
	}
	// Output:
	// host     credit 40   used 40/100
	// host     credit 40   used 80/100
	// resume   2 reservations restored
	// journal  tool_blocked   tool=credit reason=amount
	// replay   waiting at manual_review   host calls=2
}
