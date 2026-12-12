# The Go targets are inferred; these are the files the tests read that
# their imports don't bring: TestLibraryIsStdlib parses the library's
# sources, TestExamples checks the examples.
go_test "zgap_test" {
  srcs = concat(
    ["//spec:*.go", "//bundle:*.go", "//oci:*.go", "//oci/ocitest:*.go", "//target:*.go"],
    glob(["examples/**"]),
  )
}
