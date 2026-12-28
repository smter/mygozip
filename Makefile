SHELL := /bin/sh
.DEFAULT_GOAL := all

.PHONY: all test vet native engine clean

all: test vet

test:
	./scripts/verify.sh test

vet:
	./scripts/verify.sh vet

native:
	./scripts/verify.sh native

engine:
	./scripts/verify.sh engine

clean:
	rm -rf tmp/verify-native
