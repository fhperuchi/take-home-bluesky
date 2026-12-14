.PHONY: run test e2e demo

run:
	go run .

test:
	go vet ./...
	go test -race -count=1 ./...

e2e:
	./e2e/run.sh

demo:
	./demo.sh
