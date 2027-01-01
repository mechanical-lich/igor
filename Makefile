# Common jobs for igor. `make` on its own lists them.
# Works with GNU Make 3.81, which is the version macOS has.

# Setting these here keeps variables of the same name in the environment out.
# Values given on the command line, as in `make eval RUNS=5`, still win.
ARGS     =
PROFILE  =
RUNS     =
TASK     =
MODE     =
WITHOUT  =
OUT      =
PROFILES =
SUITE    = standard
UNLOAD   =

PLATFORMS    = darwin-arm64 darwin-amd64 linux-arm64 linux-amd64 linux-arm
DIST_TARGETS = $(addprefix dist-,$(PLATFORMS))

UNLOAD_FLAG  = $(if $(UNLOAD),$(if $(filter yes,$(UNLOAD)),-unload,$(if $(filter no,$(UNLOAD)),,$(error UNLOAD must be yes or no, not "$(UNLOAD)"))))
PROFILE_FLAG = $(if $(PROFILE),-profile '$(PROFILE)')
EVAL = go run ./cmd/igor-eval $(PROFILE_FLAG) \
	$(if $(RUNS),-runs '$(RUNS)') \
	$(if $(TASK),-task '$(TASK)') \
	$(if $(WITHOUT),-without '$(WITHOUT)') \
	$(UNLOAD_FLAG)
EVAL_OUT  = $(if $(OUT),-out '$(OUT)')
EVAL_MODE = $(if $(MODE),-mode '$(MODE)')

SUITE_standard = eval
SUITE_writing  = eval-writing
SUITE_plugins  = eval-plugins
SUITE_TARGET   = $(SUITE_$(SUITE))

.DEFAULT_GOAL := help

# One target at a time, even with -j: evals that overlap spoil each other's
# timings, and the go command already uses every core.
.NOTPARALLEL:

.PHONY: help run server build dist $(DIST_TARGETS) test race vet fmt fmt-check check \
	eval eval-writing eval-plugins eval-profiles clean

help: ## List the targets
	@awk -F ':.*## ' '/^[a-z-]+:.*## / { printf "  %-15s %s\n", $$1, $$2 }' Makefile
	@echo
	@echo "One platform: $(DIST_TARGETS)"
	@echo "Variables:    PROFILE, ARGS (extra flags); for evals also RUNS, TASK, MODE, WITHOUT, OUT, UNLOAD=yes|no"

run: ## Run igor from source, e.g. make run ARGS="-resume"
	@go run ./cmd/igor $(PROFILE_FLAG) $(ARGS)

server: ## Run igor-server from source
	@go run ./cmd/igor-server $(PROFILE_FLAG) $(ARGS)

build: ## Build all three commands for this computer into bin/
	go build -o bin/ ./cmd/...

dist: $(DIST_TARGETS) ## Build igor and igor-server for every platform into dist/

# dist-linux-arm64 builds into dist/linux-arm64/.
$(DIST_TARGETS): dist-%:
	CGO_ENABLED=0 GOOS=$(word 1,$(subst -, ,$*)) GOARCH=$(word 2,$(subst -, ,$*)) \
		go build -trimpath -o dist/$*/ ./cmd/igor ./cmd/igor-server

test: ## Run the tests
	go test ./...

race: ## Run the tests with the race detector, which is slower
	go test -race ./...

vet: ## Run go vet
	go vet ./...

fmt: ## Format the code
	gofmt -w cmd internal

fmt-check:
	@files=$$(gofmt -l cmd internal) || exit 1; \
	if [ -n "$$files" ]; then echo "Not formatted (run make fmt):"; echo "$$files"; exit 1; fi

check: fmt-check vet test ## Check formatting, vet and test, without changing anything

eval: ## Run the ten standard eval tasks
	$(EVAL) $(EVAL_MODE) $(EVAL_OUT) $(ARGS)

eval-writing: ## Run the eval tasks that need a plugin written
	$(EVAL) $(EVAL_MODE) -tasks eval/writing-tasks.json -fixtures eval/writing-fixtures $(EVAL_OUT) $(ARGS)

# Without MODE this runs both modes, and OUT gets a folder for each.
eval-plugins: ## Run the eval tasks about existing plugins, in full then index mode
ifeq ($(MODE),)
	$(EVAL) -mode full -seed eval/plugins -tasks eval/plugin-tasks.json $(if $(OUT),-out '$(OUT)/full') $(ARGS)
	$(EVAL) -mode index -seed eval/plugins -tasks eval/plugin-tasks.json $(if $(OUT),-out '$(OUT)/index') $(ARGS)
else
	$(EVAL) $(EVAL_MODE) -seed eval/plugins -tasks eval/plugin-tasks.json $(EVAL_OUT) $(ARGS)
endif

# Each profile starts with no model loaded, unless UNLOAD=no: one left over from
# the profile before would take memory from the next and make it look slow.
# The trap stops the whole comparison on Ctrl-C, not just the current profile.
eval-profiles: ## Run SUITE (standard, writing or plugins) for each of PROFILES in turn
	$(if $(strip $(PROFILES)),,$(error Say which profiles, e.g. make eval-profiles PROFILES="qwen4 gemma4"))
	$(if $(SUITE_TARGET),,$(error SUITE must be standard, writing or plugins, not "$(SUITE)"))
	$(if $(UNLOAD_FLAG),)
	@trap 'exit 130' INT; \
	out='$(OUT)'; out=$${out:-eval-results/profiles-$(SUITE)-$$(date +%Y%m%d-%H%M%S)}; \
	for p in $(PROFILES); do \
		$(MAKE) --no-print-directory $(SUITE_TARGET) PROFILE="$$p" OUT="$$out/$$p" UNLOAD='$(or $(UNLOAD),yes)' || exit 1; \
	done; \
	echo "Results are in $$out"

clean: ## Remove bin/ and dist/
	rm -rf bin dist
