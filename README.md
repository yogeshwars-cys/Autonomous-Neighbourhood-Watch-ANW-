# Autonomous Neighbourhood Watch (ANW)

> A research project exploring how decentralized autonomous agents can collaboratively detect abnormal behavior using only local observations and peer-to-peer communication.

---

## Vision

Traditional monitoring systems rely on centralized controllers that collect information, analyze it, and make decisions for the entire network.

Biological systems work differently.

There is no single immune cell responsible for defending the body. Every immune cell observes its local environment, reacts independently, communicates with neighboring cells, and collectively produces an intelligent global response.

Autonomous Neighbourhood Watch explores whether similar principles can be applied to distributed computer systems.

The project is intentionally **not** an Intrusion Detection System.

Instead, it investigates the more fundamental question:

> **Can autonomous agents, using only local information and decentralized communication, develop reliable global situational awareness?**

---

# Research Questions

1. Can autonomous agents detect abnormal local behavior without global knowledge?
2. How should neighboring agents communicate uncertainty?
3. How does information propagate through a decentralized network?
4. How do local decisions become reliable global behavior?
5. How resilient is the system to node failures and network partitions?
6. What simple local rules produce the most stable emergent behavior?

---

# Design Principles

* No central controller
* Local observations only
* Peer-to-peer communication
* Explainable behavior
* Fault tolerance
* Emergent intelligence
* Modular architecture

---

# Non-Goals

This project deliberately avoids:

* Machine Learning
* Large Language Models
* Centralized databases
* Cloud orchestration
* Global monitoring servers
* Signature-based IDS

These may be explored in future projects, but they are **not** required to answer the research questions above.

---

# Initial Architecture

Each autonomous node maintains only local knowledge.

```
Node
 ├── Local State
 ├── Neighbor List
 ├── Danger Score
 ├── Trust Scores
 ├── Event History
 └── Communication Module
```

Each node continuously performs the following loop:

1. Observe local environment.
2. Update internal state.
3. Share relevant information with neighbors.
4. Receive neighbor updates.
5. Adjust confidence.
6. Decide whether action is necessary.
7. Return to observation.

No node has access to complete network state.

---

# Success Metrics

The project is evaluated using system behavior rather than classification accuracy.

Metrics include:

* Detection latency
* Communication overhead
* Message complexity
* Convergence time
* Stability
* False propagation rate
* Partition resilience
* Scalability

---

# Planned Experiments

## Experiment 1

Single anomaly propagation.

## Experiment 2

Multiple simultaneous anomalies.

## Experiment 3

Random node failures.

## Experiment 4

Network partition.

## Experiment 5

Malicious node spreading false alerts.

## Experiment 6

Large-scale topology simulation.

---

# Long-Term Vision

Autonomous Neighbourhood Watch is intended to become my foundational building block for future research into decentralized adaptive systems.

Rather than solving cybersecurity directly, the project focuses on understanding the principles that allow autonomous agents to cooperate without centralized control.

The insights gained here may later be applied to distributed monitoring, cyber defense, autonomous infrastructure management, and other resilient distributed systems.

---

# Repository Status

🚧 Research in progress. Milestones 1 to 17 are implemented. Milestone 17 has been run as separate processes on one PC, not yet on separate machines.

| Milestone | Document | Outcome |
|---|---|---|
| 11.5 Repairs | [doc](docs/milestone-11.5-repairs.md) | Fixed faults in M5 to M11 found by measuring them |
| 12 Task allocation | [doc](docs/milestone-12-tasks.md) | All work finishes when 3 of 10 agents crash |
| 13 Collaborative planning | [doc](docs/milestone-13-joint-plans.md) | No contradictory plans, even across a network split |
| 14 Collective learning | [doc](docs/milestone-14-collective-learning.md) | Safe, but no proven benefit from sharing yet |
| 15 Self organization | [doc](docs/milestone-15-self-organization.md) | New leader 1.3 s after the old one dies |
| 16 Adversarial resilience | [doc](docs/milestone-16-adversarial-resilience.md) | Resists impersonation, replay, fake nodes and task hoarding |
| 17 Deployment | [doc](docs/milestone-17-deployment.md) | `anwd` agrees on and repairs a dead service |

Next: [AMOEBA](docs/amoeba/PLAN.md), the successor framework.
# yogeshwars-cys
