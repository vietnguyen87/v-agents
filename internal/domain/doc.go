// Package domain holds the entities, value types, the task state machine and the domain
// errors shared by the core packages. It imports only the standard library and carries no
// persistence or JSON tags: the SQLite adapter owns the row mapping and the api package
// owns the JSON contract.
package domain
