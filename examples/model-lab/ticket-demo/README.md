# Ticket triage demo

A fictional software support queue. No real customer records, API keys, or external data services are used. The public base model and Python packages must be downloaded once unless already cached.

## Label policy

- `bug`: existing behaviour is broken. `urgent: true` only for widespread production outages, blocked critical flows, or systemic data/payment errors. Other defects are nonurgent.
- `feature`: a request for new functionality; nonurgent in this demo.
- `question`: a request for information; nonurgent in this demo.

Each row is a user prompt and the desired assistant output. `train.jsonl` has 48 examples (12 per label combination); `holdout.jsonl` has 12 separately authored examples (3 per combination). Keep the holdout out of training. `prompt.txt` is a further interactive example with `expected.json` as its answer. These synthetic examples are deliberately simple, not representative of a production support queue.

Follow [Quickstart, section 6](../../../QUICKSTART.md#6-fine-tuning-demo-cuda) to train, serve, compare and use the model. The schema controls syntax; the labels teach the routing policy. A small adapter may not improve the base model. Do not promote on this dataset.
