package main

func Example() {
	if err := run(); err != nil {
		panic(err)
	}
	// Output:
	// Model reply: billing   Route: billing         Replay: billing
	// Model reply: refund    Route: manual_review   Replay: manual_review
}
