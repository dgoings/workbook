package webui

// Tests that stay serial, and why. Unlike internal/gitstore, only one test
// here calls t.Setenv, none calls os.Setenv or t.Chdir or runs git, and no
// test needs its own process-global environment for the whole run — there is
// no TestMain in this file for that reason.
//
//	TestNodeTestsIgnoreTheMachinesProxyAndNodeSettings — node_environment_test.go
//
// It sets proxy variables, NODE_USE_ENV_PROXY and NODE_OPTIONS on the test
// process with t.Setenv, to show the node and Chrome the tests start never
// see them, and t.Setenv cannot be used in a parallel test.
//
//	TestServeStopsCleanlyWhenContextIsCancelled — server_test.go
//	TestServeLetsAnInFlightRequestFinish — shutdown_test.go
//
// Both call http.Get, which goes through http.DefaultClient and its
// process-global keep-alive connection pool (http.DefaultTransport). Neither
// closes its transport's idle connections when it is done, so running these
// in parallel with the rest of the package could let a connection pooled
// against a listener that has since shut down answer either of these, or let
// a connection either of these pools answer a later test on a listener that
// no longer exists. Giving each its own http.Client with its own Transport
// (closed in a t.Cleanup) would let them run parallel; until that lands,
// they stay serial. Nothing else in the package needs to be serial:
// no other test writes a package-level variable, sets an environment variable,
// changes the working directory, or shares a filesystem path, a fixed port,
// or a git repository with another test.
//
// Four t.Run groups keep their subtests serial rather than parallel, because
// each shares a mutable counter or observer across the subtests in its
// closure with cumulative or exact-contents assertions:
// TestHandlerDependencyMutationsRequireEmptyRequestBodies (handler_test.go),
// TestHandlerRejectsEncodedDependencyPathAliases (handler_test.go),
// TestNewHandlerRoutesEveryOptionToItsOwnRoute (options_test.go), and
// TestShippedPriorityColorsClearAAAgainstTheCard (priority_chip_test.go).
// Their parent tests still run in parallel against the rest of the package;
// only their subtests are left without it.
