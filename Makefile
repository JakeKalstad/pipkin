
.PHONY: all build install extension install-extension install-xlsx test test-e2e clean

APP := pipkin
EXT_DIR := extension
VSIX := pipkin-vscodium-0.21.0.vsix

all: install install-extension

build:
	go build -o $(APP) ./cmd/pipkin

install: build
	sudo install -m 755 $(APP) /usr/local/bin/$(APP)

extension:
	cd $(EXT_DIR) && npx --yes @vscode/vsce package --no-dependencies --out ../$(VSIX)

install-extension: extension
	codium --install-extension $(VSIX) --force

test:
	go test ./...
	cd $(EXT_DIR) && npm test

test-e2e: build
	python3 tests/e2e.py ./$(APP)

clean:
	rm -f $(APP) $(VSIX)

install-xlsx:
	@set -eu; \
		config="$${PIPKIN_CONFIG:-$$HOME/.config/pipkin/config.json}"; \
		venv="$$(dirname "$$config")/xlsx-venv"; \
		python3 -m venv "$$venv"; \
		"$$venv/bin/python" -m pip install 'openpyxl>=3.1,<4'

.PHONY: install-model-lab install-model-lab-core test-model-lab
MODEL_LAB_PYTHON ?= python3
MODEL_LAB_CORE_VENV ?= $(HOME)/.config/pipkin/model-lab-core-venv
install-model-lab-core:
	$(MODEL_LAB_PYTHON) -I -m venv "$(MODEL_LAB_CORE_VENV)"
	"$(MODEL_LAB_CORE_VENV)/bin/python" -I -m pip install -r requirements-model-lab-core.txt
	"$(MODEL_LAB_CORE_VENV)/bin/python" -I -m pip check
	"$(MODEL_LAB_CORE_VENV)/bin/python" -I -c 'import jsonschema, lark; print("Model Lab core ready")'

install-model-lab:
	$(MODEL_LAB_PYTHON) -I -m venv .venv-model-lab
	.venv-model-lab/bin/python -I -m pip install -r requirements-model-lab.txt
	.venv-model-lab/bin/python -I -m pip check

test-model-lab:
	python3 -m unittest discover -s tests -p 'test_model_lab.py'
	python3 -m unittest discover -s tests -p 'test_model_lab_distributed.py'

.PHONY: quickstart-smoke
QUICKSTART_PYTHON ?= python3
quickstart-smoke: build
	$(QUICKSTART_PYTHON) tests/quickstart_smoke.py ./$(APP)

.PHONY: test-kubernetes
test-kubernetes:
	python3 -m unittest discover -s tests -p 'test_model_lab_kube.py'
	python3 -m unittest discover -s tests -p 'test_compute_profiles.py'

.PHONY: training-image helm-check
TRAINING_IMAGE ?= pipkin-training:demo
training-image:
	docker build -f deploy/kubernetes/Dockerfile.training -t "$(TRAINING_IMAGE)" .

helm-check:
	helm lint deploy/helm/pipkin-compute
	helm template pipkin deploy/helm/pipkin-compute --namespace pipkin >/dev/null

.PHONY: test-distributed-runtime
# Optional: choose an isolated interpreter with PyTorch installed (CPU is sufficient).
DISTRIBUTED_TEST_PYTHON ?= python3
test-distributed-runtime:
	$(DISTRIBUTED_TEST_PYTHON) tests/distributed_runtime.py

.PHONY: dev web check install-local test-browser go-race
# No sudo, editor installation, Kubernetes or GPU required for ordinary development.
dev: build
	./$(APP) .

web: build
	PIPKIN_MODEL_LAB_WEB=1 LISTEN_URL="$${LISTEN_URL:-http://127.0.0.1:8787}" ./$(APP) --web .

install-local: build
	mkdir -p "$(HOME)/.local/bin"
	install -m 755 $(APP) "$(HOME)/.local/bin/$(APP)"

# Offline tests, including compute plans and all supported entry points.
check: test test-model-lab test-kubernetes quickstart-smoke test-e2e

go-race:
	go test -race ./...

test-browser: build
	python3 tests/browser_smoke.py ./$(APP)

.PHONY: hardening-check
# Offline verification; browser and actual GPU/cluster checks remain separate.
hardening-check: check go-race
	go vet ./...

.PHONY: dependency-lock dependency-audit
dependency-lock:
	./scripts/dependency-security.sh lock

dependency-audit:
	./scripts/dependency-security.sh audit
