BIN := bin

# AWS profile holding the Cloudflare R2 S3 credentials (static keys).
# Pinning it here stops AWS_PROFILE from shadowing it with an SSO work profile,
# which R2 rejects ("Credential access key has length 20, should be 32").
R2_PROFILE := solax-data

.PHONY: all build harvest serve demo fetch-solax fetch-octopus fetch-tariffs clean

all: build

build: harvest serve demo

harvest:
	go build -o $(BIN)/harvest ./cmd/harvest

fetch-solax: harvest
	AWS_PROFILE=$(R2_PROFILE) $(BIN)/harvest fetch-solax $(ARGS)

fetch-octopus: harvest
	AWS_PROFILE=$(R2_PROFILE) $(BIN)/harvest fetch-octopus $(ARGS)

fetch-tariffs: harvest
	AWS_PROFILE=$(R2_PROFILE) $(BIN)/harvest fetch-tariffs $(ARGS)

fetch-axle: harvest
	AWS_PROFILE=$(R2_PROFILE) $(BIN)/harvest fetch-axle $(ARGS)

serve:
	go build -o $(BIN)/serve ./cmd/serve

demo:
	go build -o $(BIN)/demo ./cmd/demo

clean:
	rm -rf $(BIN)
