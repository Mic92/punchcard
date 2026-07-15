package main

// The PostgreSQL query file and store adapter are derived from their SQLite
// counterparts; sqlc then generates the per-dialect query packages.

//go:generate go run ./internal/gencode
//go:generate sqlc generate
