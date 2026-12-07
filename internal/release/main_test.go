package release_test

// Tests that stay serial, and why:
//
//	TestVersionCommandReportsInjectedBuildMetadataAsJSON — release_test.go
//
// It replaces release.Version and release.Commit, which every other test that
// runs the version command in this process reads.
