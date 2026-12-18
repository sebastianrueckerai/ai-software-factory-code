# 0003. A new test file tests exported names

Date: 2026-12-11
Decided by: a human
Case: none
Replaces: none

## Situation

A test file in the package it tests can reach every private name of that package. In the engine, every test could reach every private name. So no test had a home, and a session could not see which test to extend. The plan of 2026-12-09 counted 4,848 tests. Of these, 2,340 used `fakeStore`, a stand-in for the store. Of 289 test files, 245 used a helper or a private name of another part. The old tests had no plan behind them, so they stopped being the measure of a part.

## Decision

The tests of a part are written fresh, as an external test package. Such a file declares the package name with the suffix `_test` and reaches the exported names only. There is no `export_test.go` exception. A test that needs stored data runs on Postgres. A package gets no more internal test files than it had at the merge base.

## Rules

- `structure/internal-test-files`: a package directory has no more test files of its own package than at the merge base. A new test file declares the `_test` package and tests exported names. The reason is in the situation: private names let every test reach every part, so no test has a home.
