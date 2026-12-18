# Architecture interview profile

Gathers architectural requirements and constraints for the architecture
documents. Follow `INTERVIEW_GUIDELINES.md` for preparation, behavior,
classification, temporary discovery material and the approval gate —
this profile only defines what to explore and what good output looks
like.

This profile gathers requirements and constraints, rather than
prematurely dictating a particular design. Use the approved brief
discovery as context; when a finding conflicts with the approved brief
or an existing architecture document, pause with a `conflict` blocker,
let the owner resolve it, and never silently modify previously approved
requirements.

## Areas to explore

Use these areas as a guide, not a questionnaire. Skip what the existing
catalog already establishes; ask about changes and gaps.

**Workload and scale**
- Expected number of users, tenants and concurrent sessions.
- Request volume and workload patterns.
- Data volume and growth.
- Batch, streaming or real-time processing.
- Expected growth and scaling requirements.

**Performance**
- Latency expectations.
- Throughput requirements.
- Resource-intensive operations.
- User-facing responsiveness.
- Background processing requirements.

**Availability and resilience**
- Availability expectations.
- Recovery objectives.
- Fault tolerance.
- Geographic redundancy.
- Backup and disaster recovery.
- Acceptable degradation during failures.

**Security and privacy**
- Authentication and authorization requirements.
- Tenant isolation.
- Data sensitivity.
- Encryption requirements.
- Secrets management.
- Auditability and compliance.
- Administrative access.

**Deployment and infrastructure**
- Cloud provider and hosting constraints.
- Containerization and orchestration.
- Networking and connectivity.
- Environment separation.
- Infrastructure-as-code requirements.
- CI/CD and release practices.

**Technology constraints and preferences**
- Required languages and frameworks.
- Existing technology investments.
- Preferred databases and messaging technologies.
- Restrictions on dependencies or managed services.
- Licensing and operational considerations.

**Data architecture**
- Relational, document, object or other storage needs.
- Consistency requirements.
- Transaction boundaries.
- Data retention and archival.
- Search and analytics requirements.

**Integration architecture**
- External APIs and services.
- Synchronous versus asynchronous interactions.
- Event-driven processing.
- Messaging and delivery guarantees.
- Integration security.

**Operations and observability**
- Logging, metrics and tracing.
- Alerting and monitoring.
- Operational ownership.
- Support expectations.
- Deployment and rollback requirements.

**Cost**
- Infrastructure budget.
- Expected operating cost.
- Managed-service preferences.
- Cost constraints and tradeoffs.

## Avoid premature design decisions

Distinguish architectural requirements from implementation choices:

- "The system must support 10,000 concurrent users" is a requirement.
- "The system must run on Kubernetes" is a constraint only when
  explicitly required.
- "Kubernetes might be a good fit" is a recommendation.
- "Use a particular messaging product" is a design decision only after
  it has been evaluated and accepted.

Do not force the owner to select specific products or technologies when
the requirements are not yet sufficient to make that decision.

## Discovery output

The temporary architecture discovery material should include:

- Workload characteristics.
- Performance requirements.
- Availability and resilience expectations.
- Security and privacy requirements.
- Infrastructure and deployment constraints.
- Technology preferences and restrictions.
- Data architecture requirements.
- Integration requirements.
- Operational expectations.
- Cost constraints.
- Assumptions, recommendations and open questions.

Classify every finding per the guidelines and map each item to the
durable artifact it would become (architecture overview, interfaces,
component, decision) so the review step can explain the proposed
changes.

## Quality gate

Before presenting the results for approval, verify:

- The expected workload is reasonably characterized.
- Important nonfunctional requirements are captured.
- Security and tenant-isolation concerns have been addressed where
  applicable.
- Deployment and infrastructure constraints are understood.
- Major technology constraints are identified.
- Operational and cost expectations are considered.
- Unresolved architectural questions are explicit.

Do not invent precise capacity or availability targets when the owner
has not supplied them.
