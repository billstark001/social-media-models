# EHK model description: recommendations, opinions and follow ties

This description follows the seven elements of the [ODD protocol (2020)](https://www.jasss.org/23/2/7.html). It describes the extended Hegselmann–Krause (EHK) model used in *Segregation Before Polarization: How Recommendation Strategies Shape Echo Chamber Pathways*. The HK model is the focus; the simulator's other dynamics are summarized in Section 7.3. The description was translated from the Chinese model description and checked against the Go implementation on 8 December 2026 (source baseline `08a18d0`).

For commands, experiment designs, data selection and figure reproduction, see the analysis repository's [EHK reproduction guide](https://github.com/billstark001/extended-hk-model/blob/main/docs/paper-reproduction.md). The paper's Methods and Supplementary Materials give the full numerical measurement and experimental protocols. This document describes the current model rules; historical simulations retain the rules and provenance of their generating versions.

## 1. Purpose and patterns

The model examines how content recommendation changes the relative development of opinion separation and homophily in follow ties, and how reposting and retained posting history affect their coevolution. The main comparison is between opinion-based recommendation, which selects content by opinion proximity, and structure-based recommendation, which selects content by network proximity. The paper's main scan uses the M9 mixtures of these algorithms. Uniform Random recommendation and the two weighted-sampling variants provide baselines and sensitivity comparisons (Section 7.2). All algorithms recommend posts; agents subsequently decide whether to replace follow ties.

The patterns of interest are the formation of single or multiple opinion peaks, increasing concordance along follow ties, different sequences of opinion and network change leading to similar endpoints, and divergence between shared content and its sharer's current opinion through reposting. Comparisons use state trajectories, terminal opinion composition, rewiring activity and network closure. Separate experiments examine responses to recommendation switching. The model supports mechanism comparisons; its parameters have not been jointly calibrated to a particular real platform.

## 2. Entities, state variables and scales

The system contains a fixed set of agents $V=\{0,\ldots,N-1\}$ and a directed simple graph $G(t)=(V,E(t))$. An edge $i\to j$ means that $i$ follows $j$, so information flows from $j$ to $i$. There are no self-loops or parallel edges; reciprocal follows count as two directed edges.

| Entity | State variable | Meaning |
| --- | --- | --- |
| Agent $i$ | $x_i(t)\in[-1,1]$ | Current one-dimensional opinion |
| Agent $i$ | $c_i(t)$ | Currently shared post |
| Agent $i$ | $H_i(t)$ | Recent shared-post records, with capacity $\max(k_h,1)$ |
| Network | $E(t)$ | Follow ties; successful rewiring preserves each agent's actual out-degree |
| Structure recommender | Candidate scores and validity flags | Ranked variants cache perturbed scores; the weighted variant caches raw common-neighbor scores. Affected rows are invalidated after rewiring. |

A post is $c=(o,s,\tau)$: its original author, original publication round and opinion value. Its holder or sharer $h$ can differ from its original author. Reposting preserves the original post record; an original post contains its author's updated opinion. The same original post can appear through multiple holders or history slots.

The interval endpoints represent opposing positions, and zero is the coordinate midpoint. Distance is $|x_i-x_j|$, including distances across zero. The scale is an affine choice: transforming $z\in[0,1]$ to $x=2z-1$ and scaling the confidence radius by two preserves the confidence relation and HK update.

There is no geographical space. One round is the time unit: every agent updates once and shares one post. Rounds are not converted to real days. Agents neither enter nor leave. In-degree can change, whereas successful rewiring preserves out-degree. Agents with zero out-degree can receive recommendations and adjust their opinions, but rewiring cannot give them their first follow tie.

## 3. Process overview and scheduling

Let $S_t$ denote the state after $t$ completed rounds. Each round proceeds as follows.

| Order | Process | State read or committed |
| --- | --- | --- |
| 1 | Prepare recommendation indices and perturbations | Read $S_t$; valid Structure cache rows can be reused |
| 2 | Randomly permute all agents | Each agent is evaluated once |
| 3 | Obtain followed and recommended posts; partition them by concordance | All agents read $S_t$ |
| 4 | Compute the next opinion, shared post and proposed follow replacement | Original posts use the next opinion; reposting and rewiring eligibility use the current opinion |
| 5 | Commit after all agents have been evaluated | New opinions, posts and ties enter $S_{t+1}$; shared posts are appended to history |
| 6 | Invalidate affected Structure cache rows, record observations and check stopping | Read completed state $S_{t+1}$ |

The random permutation changes the order of random draws, but updates are committed synchronously. No agent reads another agent's newly computed state within the same round. New posts become visible in the next round. Reposting and rewiring have separate probability decisions and can both occur in one round.

## 4. Design concepts

### 4.1 Basic principles

Opinion adjustment follows bounded confidence: only post values sufficiently close to the recipient's opinion enter the mean. Social selection removes a follow tie to a sharer of discordant content and replaces it with a tie to the original author of a concordant recommended post. Recommendations thus provide both opinion inputs and potential follow targets. Reposting separates shared content from the sharer's current opinion.

### 4.2 Emergence

Opinion peaks, network closure and the relative progression of opinion separation and homophily arise from the agent rules. Groups and pathways are identified by observation; they are not predefined agent identities or decision inputs.

### 4.3 Adaptation

Agents respond to content by adjusting opinions and replacing follow ties. Behavioral parameters remain fixed during ordinary runs. Agents do not learn or forecast recommendation benefits. Recommendation switching in experiments is imposed by an external controller.

### 4.4 Sensing

Agents receive their followees' currently shared posts and the list actually returned by the platform, and assess concordance using post values. Depending on the algorithm, the recommender can access all agents' opinions, the graph or retained shared-post records. This is an assumption about the information available to the platform.

### 4.5 Interaction

Every displayed concordant entry has equal weight in the opinion mean, including repeated appearances of the same original post. Rewiring removes the sharer of a discordant post and follows the original author of a concordant recommended post. Reposting changes the content visible in the following round.

### 4.6 Stochasticity

Random elements include the initial graph and opinions, agent order, recommendation exploration and perturbations, selection within exact-score ties, history-age sampling, reposting and rewiring. Different recommendation algorithms can consume different random draws after a common initialization. Reproducible runs retain the resolved seeds, named random-stream states and stateful recommendation caches; implementation and checkpoint details are in [architecture](architecture.md) and [trajectory storage](trajectory.md).

### 4.7 Observation

Observations refer to the initial state or completed states after synchronous commitment. Observation times are specified by each experimental protocol. In ordinary runs, observations do not feed back into agent behavior. The measures below describe global opinion composition, local homogeneity, follow ties and pathways, and are interpreted together.

#### Main state and pathway measures

**Global opinion-template similarity $I_p$ and local opinion homogeneity $I_s$.** Gaussian kernel density estimation (KDE) gives $f^O$ from distances $|x_i-x_j|$ over all distinct unordered agent pairs $i<j$, and $f^S$ from distances along all directed follow ties. A reciprocal pair contributes two entries to $f^S$. Each density is compared with a clustered and a random reference:

$$
I_p=1-\frac{d_{\rm JS}(f^O,f_C^O)}{d_{\rm JS}(f_C^O,f_R)},\qquad
I_s=1-\frac{d_{\rm JS}(f^S,f_C^S)}{d_{\rm JS}(f_C^S,f_R)}.
$$

Here $d_{\rm JS}$ is the Jensen–Shannon distance. With $m=(f+g)/2$,

$$
d_{\rm JS}(f,g)=\sqrt{\frac12\int f(z)\log\frac{f(z)}{m(z)}\,dz
+\frac12\int g(z)\log\frac{g(z)}{m(z)}\,dz}.
$$

The random reference $f_R$ is a Gaussian-smoothed version of the distance distribution of two independent uniform opinions; its unsmoothed density is $1-z/2$ on $0\le z\le2$. The global clustered reference $f_C^O$ is an equal-weight idealization of two equally sized, internally uniform groups: half the distance mass is at zero and half at separation $L$, followed by Gaussian smoothing. At each observed state, $L$ is the mean distance over all agent pairs whose distance is at least $\epsilon$, or $\epsilon$ if no such pair exists. The local clustered reference $f_C^S$ is a Gaussian centered at zero distance with standard deviation $.01$.

Higher $I_p$ means greater similarity to this specified two-group template. Higher $I_s$ means greater concentration of follow-edge opinion gaps near the zero-distance reference. Both have upper bound one and can be negative. $I_p$ does not directly measure intergroup distance, and consensus need not give $I_p=0$. $I_s$ is missing when there are no follow ties.

**Follow-edge homophily $I_h$.** First compute the concordant-followee fraction for each positive-out-degree agent and average these fractions with equal agent weights. Normalize against the fixed uniform-opinion random-mixing reference:

$$
\rho_\epsilon=\frac1{|V_+|}\sum_{i\in V_+}
\frac{\#\{j\in F_i:|x_i-x_j|<\epsilon\}}{|F_i|},\qquad
I_h=\max\left\{0,\frac{\rho_\epsilon-b_\epsilon}{1-b_\epsilon}\right\},
\quad b_\epsilon=\epsilon-\frac{\epsilon^2}{4}.
$$

$F_i$ is agent $i$'s followee set and $V_+$ contains agents with positive out-degree. The normalization applies to $0\le\epsilon<2$. Larger values mean that ties are more concentrated among agents with similar opinions. Opinion convergence on a fixed graph can also increase $I_h$. This measure uses equal agent weights and a strict $<\epsilon$ boundary, whereas behavioral concordance uses $\le\epsilon$. It is missing when there are no positive-out-degree agents.

**Pathway tendency $I_w$.** In completed-time order $0=t_0<\cdots<t_m=T$,

$$
I_w(T)=\sum_{r=0}^{m-1}
\frac{I_h(t_r)+I_h(t_{r+1})}{2}
[I_p(t_{r+1})-I_p(t_r)]
+[1-I_p(T)]I_h(T).
$$

The sum retains negative contributions when $I_p$ decreases. The last term completes the trajectory horizontally to $I_p=1$ at terminal $I_h$. Larger values indicate a stronger segregation-before-polarization (SbP) tendency; smaller values indicate a stronger polarization-before-segregation (PbS) tendency. The main analysis uses $I_w<.6$ and $I_w\ge.6$ as the low- and high-tendency groups, respectively, with cutoff sensitivity from $.5$ to $.7$. Path amplitude and endpoint also affect the index: it is neither a probability nor a strict first-passage ordering, and it is not clipped to $[0,1]$.

For numerical evaluation, at most 10,000 distances are sampled for each observed distance density, while $L$ still uses all pairs. The three state indices jointly control adaptive trajectory sampling. Bandwidths, density normalization, finite grids and sampling accuracy are specified in the paper's Supplementary Materials and implemented in the analysis repository's [`ehk.metrics`](https://github.com/billstark001/extended-hk-model/tree/main/src/ehk/metrics). These paper indices are distinct from the Go runtime's supplementary pathway measurements described below.

#### Terminal composition, network closure and realized activity

- **Opinion-peak count** measures distinguishable opinion concentrations. Fit a Gaussian KDE to all opinions on 1,001 grid points over $[-1,1]$, using the larger of Scott's bandwidth and $.1$ as kernel standard deviation. Count local peaks at least 10% as high as the maximum density and at least 50 grid points apart, including boundary peaks. A single peak does not establish exact consensus.
- **Directed closed-triad count** measures transitive closure. For directed adjacency matrix $A$, $N_\triangle=\sum_{i,j}A_{ij}(A^2)_{ij}$ counts roles with both $i\to k\to j$ and $i\to j$. One unordered set of three agents can contribute multiple counts.
- **Realized opinion displacement and rewiring activity** distinguish parameters from responses. If $B(t)$ is the number of successful rewirings from $t$ to $t+1$, record $R(t)=B(t)/N$ and $V(t)=N^{-1}\sum_i|x_i(t+1)-x_i(t)|$. Summing over rounds gives cumulative event counts and opinion activity.

#### Supplementary measures for separate samples and interventions

**Bridge opportunities and continuity.** Separate bridge samples first identify persistent opinion-density cores and freeze their membership within an observation epoch. For a core pair and one of its sides, a signal must either lie between the current opinion bands of the two cores with a holder outside both cores, or originate in the opposite core. The latter role does not require an outside holder. The signal qualifies for that side if at least one core member following its holder satisfies $|x_i-v|\le\epsilon$. An opinion signal has $v=x_j$ and source $j$; a post signal uses the holder's current post value and original author. Qualification on either side suffices. Opinion, post and their union channels are recorded separately; unions over core pairs deduplicate holders. Qualification measures compatible opportunities through follow ties.

Within a window of length $W$, let $A_\gamma$ be known active holder-rounds, $I_\gamma$ known inactive holder-rounds after previous qualification, and $L_\gamma,R_\gamma$ observed loss and regeneration counts. The channel is denoted by $\gamma$. With fully known qualification, mean abundance is $A_\gamma/W$, and loss and regeneration rates per thousand at-risk holder-rounds are $1000L_\gamma/A_\gamma$ and $1000R_\gamma/I_\gamma$. Exposure uses the left-closed, right-open window; events use the left-open, right-closed window. Unknown qualification is excluded from risk denominators. If qualification is partly unknown, $A_\gamma/W$ is only a lower bound and the complete point estimate is unavailable. Zero-length windows and zero risk denominators also give unavailable values.

Continuity is summarized by the first 16 rounds' restricted mean qualification duration, $\mathrm{RMST}_{16,\gamma}=\int_0^{16}\widehat S_\gamma(u)\,du$. The Kaplan–Meier estimate uses spells with known onsets and equal total weight per holder within each run, channel and window. Changes in reference core pairs or observation domain end the epoch; spells do not continue across epochs. Epoch endings, window endings and observation gaps are censoring events, rather than losses. Unsupported tails are not extrapolated, and unavailable values are not filled with zero. These observations do not establish actual delivery or opinion influence. The detector, lineage, epoch and censoring contracts are in [group and bridge measurements](groups.md) and the paper's Supplementary Materials.

**Opinion separation $P$ and excess edge concordance $E$.** Separate intervention experiments use these frequently evaluated state measures. $P$ is the largest balanced population mass in two narrow, separated opinion intervals:

$$
P(t)=2\max_{J_1,J_2}\min\{\widehat\mu_t(J_1),\widehat\mu_t(J_2)\},
$$

where $\widehat\mu_t(J)$ is the fraction of agents in $J$. Each interval has width at most $\epsilon/2$ and the gap between them is strictly greater than $\epsilon$. Two equally sized, narrow and separated groups can give $P=1$; consensus gives zero. Excess edge concordance subtracts current all-pair concordance from follow-edge concordance:

$$
C_{\rm edge}=\frac{\#\{(i,j)\in E(t):|x_i-x_j|\le\epsilon\}}{|E(t)|},\qquad
C_{\rm pair}=\frac{\#\{i<j:|x_i-x_j|\le\epsilon\}}{\binom N2},\qquad
E_{\rm excess}=C_{\rm edge}-C_{\rm pair}.
$$

Experiments abbreviate $E_{\rm excess}$ as $E$; context distinguishes it from the edge set $E(t)$. It uses equal edge weights, the current opinion distribution as reference, and retains negative values. These conventions differ from $I_h$. With follow ties and $0<\epsilon<2$, consensus gives $E=0$ and $I_h=1$. Both can change through opinion adjustment on a fixed graph; actual rewiring is recorded separately by $R(t)$. See the [measurement API](measurements.md) and paper's intervention protocol for evaluation and comparison units.

## 5. Initialization

The initial graph is directed Erdős–Rényi: every $i\ne j$ independently forms $i\to j$ with probability $k_o/(N-1)$. Opposite directions are sampled independently. Opinions are independently uniform on $[-1,1]$ and independent of the graph.

Each agent initially holds one self-authored post with value $x_i(0)$. History begins with this one record and is not prefilled. Each round appends the latest shared post and removes the oldest entry when capacity $\max(k_h,1)$ is exceeded. Reposts and repeated original posts occupy history slots. At $k_h=0$, the current post remains available but recommendation from multiple historical slots is disabled.

The following are the paper's main-scan settings. Constructor defaults are given where applicable and are not the paper's design values.

| Parameter | Go field or algorithm | Meaning | Main scan | Constructor default |
| --- | --- | --- | --- | --- |
| $a$ | Recommender name | Recommendation rule (Section 7.2) | OpinionM9, StructureM9 | Selected by caller or scenario |
| $N$ | Agent count | Population size | 500 | Selected by caller or scenario |
| $k_o$ | Network configuration | Expected initial out-degree | 15 | Selected by caller or scenario |
| $\epsilon$ | `HKParams.Tolerance` | Behavioral confidence radius | $.45$ | $.25$ |
| $\alpha$ | `HKParams.Influence` | Fractional movement toward the concordant-post mean | $.005,.01,.03,.05,.1,.3,.5,1$ | $1$ |
| $q$ | `HKParams.RewiringRate` | Attempt probability conditional on rewiring eligibility | Same eight values as $\alpha$ | $.1$ |
| $p$ | `HKParams.RepostRate` | Reposting probability conditional on reposting eligibility | $0,.1,.25,.5$ | $.3$ |
| $k_R$ | `RecsysCount` | Requested recommendation budget per agent and round | 10 | 10 |
| $k_h$ | `PostRetainCount` | Shared-post history parameter per agent | OpinionM9: $0,2,6$; StructureM9: $0$ | 3 |
| Recommendation noise SD | `NoiseStd` | Recipient-opinion perturbation in Opinion; score perturbation in Structure | $.1$ for both, with different injection points | Depends on recommender |
| M9 exploration quota | M9 mixture | Random request share | One of ten requested slots | Depends on mixture |

Agents share behavioral parameters, with $\alpha,p,q\in[0,1]$. Equality $\alpha=q$ means equal nominal parameter values. Realized opinion displacement also depends on the concordant-post mean, and realized rewiring depends on eligibility and available targets. The confidence radius $.45$ is a study design value.

## 6. Input data

Baseline simulations use no external time series, event data, real networks or observed posts to drive evolution. Parameters and initialization follow Section 5. Agents generate subsequent posts; history recommendation uses shared records accumulated within the model.

### External experimental controls

Separate intervention experiments change recommendation or display rules through an external controller. Stage comparisons generate an OpinionM9 reference trajectory to round 2,048, then branch at selected checkpoints to continue OpinionM9 or switch to StructureM9, tracking each branch for 512 rounds. The two branches share the checkpoint's graph, opinions, current posts, retained history and random-generator states. Switching preserves $\alpha,p,q,k_R,k_h$ and initializes Structure with an empty cache; subsequent random draws can diverge. Reference and branch trajectories use fixed horizons rather than ordinary early stopping.

Checkpoints are chosen chronologically from protocol-specified candidate times using then-observed $P,E$ and activity. An early point requires $P<.4$ and $E<.1$. After finding it, a middle point requires $P\ge.4$ or $E\ge.1$ without satisfying the late condition. A late point requires at least 128 completed rounds and, in each of the two immediately preceding, nonoverlapping 16-round windows, mean absolute opinion displacement at most $.001$ and successful rewiring rate at most $.01$ per agent and round. Late selection has priority, can occur without early or middle selection, and ends the search. Some stages can therefore be absent. The paper's intervention protocol specifies candidate times and observation frequency.

Late-stage treatments add the following branches to ordinary StructureM9, using existing model posts:

- **Cross-camp original-post insertion.** Insert at most one current original post per recipient and round. Recipient and post value must lie on opposite sides of zero, both have absolute value greater than $\epsilon/4$, and be within $\epsilon$ of each other. The author must be neither the recipient nor a current followee. No insertion occurs if ordinary recommendations already contain a post satisfying the same cross-zero and distance conditions, or if no candidate exists. Otherwise take the first eligible original post in fixed agent enumeration, fill an empty slot or replace the last non-exploration slot, and preserve the recommendation budget.
- **Hiding reposts.** In separate $p>0$ branches, exclude repost placements during post selection and display eligibility checks in both exploration and ranked components, including reshares of one's own older posts. Each component continues its own candidate search after filtering. M9 does not transfer unused quota between components. Post production probabilities and followed-post feeds retain their ordinary rules.

A separate timing experiment compares switching at round 128 with online switching at the first $E\ge.1$. Both switch OpinionM9 to StructureM9 for 512 rounds and then restore it. The online condition is checked before each update; if not triggered earlier, switching is forced at round 1,536. All timing branches run to round 2,048. Full protocols and analysis units belong to the paper's Supplementary Materials and the analysis repository's [staged-switching](https://github.com/billstark001/extended-hk-model/blob/main/experiments/paper/interventions/staged_switching/README.md) and [timing](https://github.com/billstark001/extended-hk-model/blob/main/experiments/paper/interventions/timing/README.md) guides.

## 7. Submodels

### 7.1 Content reception and concordance

Let $F_i(t)$ be agent $i$'s followee set. Its followed-post list is $A_i(t)=[c_j(t):j\in F_i(t)]$, with one currently shared post per followee and the sharer identity retained. Its recommended list $R_i(t)$ contains at most $k_R$ entries.

An entry is concordant when $|\tau(c)-x_i(t)|\le\epsilon$ and discordant otherwise. Partitioning yields concordant followed posts $N_i(t)$, discordant followed posts $D_i^A(t)$ and concordant recommended posts $M_i(t)$. Eligibility uses the pre-update opinion. Every returned entry is assessed, and repeated appearances count separately.

### 7.2 Recommendation

The algorithm parameter $a$ can select Random, Opinion, Structure, OpinionM9, StructureM9, OpinionRandom or StructureRandom. Opinion and Structure use rankings. M9 denotes a mixture with uniform exploration; a Random suffix denotes score-weighted sampling. The main scan uses the two M9 algorithms; the others support supplementary comparisons. Candidate scope, noise location and persistence, and history handling can also differ, so comparisons concern the complete implementations.

#### Common post selection and filtering

Random, Structure and both weighted variants first select a holder and then a post. At $k_h=0$, use its current post. At $k_h>0$, uniformly draw one of the latest $k_h$ age positions; if that slot does not yet exist, fall back to the current post. Age counts the holder's shared-record positions, with age zero the latest share. A recently reshared old original post can therefore occupy age zero. Discard a selected post if its original author is the recipient or a current followee; do not redraw within that holder. Opinion has the separate history-index rule below. Each M9 component follows its own rule.

#### Random

Visit agents in a uniformly random order without replacement, skipping the recipient and currently followed holders. Apply common post selection and author filtering to each remaining holder until the request is filled or candidates are exhausted. The random unit is the holder, rather than the set of distinct posts. The same original post may be returned through different holders.

#### Opinion

Build a sorted opinion index each round. Without history, candidates are markers at each agent's current opinion; selecting one displays that holder's current post. Filtering excludes posts authored by the recipient or its current followees, rather than directly excluding followed holders. Thus a followed holder can supply a repost by an unfollowed author.

With history, candidates are retained records whose original author equals their holder, indexed by recorded post value. Exclude the recipient and its followed holders. A holder can supply multiple records, including reshares of its own older posts. Moving from $k_h=0$ to positive history enables this history-index rule as well as changing capacity; only comparisons among positive $k_h$ values vary capacity under the same indexing rule.

For each recipient and round, draw $\xi_i\sim\mathcal N(0,\sigma_O^2)$ and compare candidate distances to $y_i=x_i+\xi_i$, without clipping $y_i$. The paper uses $\sigma_O=.1$. The index always retains the recipient's unperturbed current-opinion marker, used only for positioning in history mode. Search begins on the two sides of that marker and repeatedly takes the closer frontier group relative to $y_i$. All entries with the same value belong to the group; exactly equidistant frontiers on the two sides are sampled together. Draw within a group uniformly without replacement, apply filtering, and continue outward until filled or exhausted. Because search starts from the unperturbed marker, this procedure cannot be replaced by globally sorting all candidates by distance to $y_i$.

#### Structure

Let $U_i$ be the union of incoming and outgoing neighbors. Compute common-neighbor score $s_{ij}=|U_i\cap U_j|$. Candidates require $s_{ij}>0$ and $j\ne i$. Perturb the scores by

$$
\eta_{ij}\sim\mathcal N(0,\sigma_S^2),\qquad
\widetilde s_{ij}=\max\{s_{ij}(1-2\eta_{ij})+\eta_{ij},0\}.
$$

The paper uses $\sigma_S=.1$. Perturbations are drawn separately for each recipient's candidate row; $\eta_{ij}$ need not equal $\eta_{ji}$. A positive raw score remains a candidate if perturbation reduces it to zero. Select holders by descending perturbed score. Exact-score ties are sampled uniformly without replacement afresh on each query. Apply common post selection and original-author filtering until filled or exhausted. A followed holder can remain a candidate; the author condition determines whether its selected post can be displayed.

With the default cache enabled, perturbed scores persist across rounds. After rewiring is committed, invalidate rows for every rewiring actor, removed target and added target, together with their undirected one-hop neighbors in the committed graph. The next request to an invalid row recomputes its scores and noise. Sampling within exact-score ties is fresh on every query even while scores remain cached.

#### M9 mixtures

OpinionM9 and StructureM9 concatenate Random with their respective ranking rule. M9 assigns 90% of the request quota to ranking and 10% to Random. The exploration quota is $\lfloor .1k_R+.5\rfloor$ and ranking receives the remainder. For $k_R=10$, request one Random entry first, then nine ranked entries. Either component may return fewer entries. There is no deduplication or quota transfer between components, so the returned list need not have a 90/10 composition.

#### Weighted-sampling variants

OpinionRandom and StructureRandom sample holders without replacement using opinion-proximity and common-neighbor weights, respectively. The paper uses these without an additional uniform mixture. OpinionRandom defines

$$
b_{ij}=\max\left\{1-\frac{|x_i-x_j|}{\tau_R},0\right\},\qquad
w_{ij}=\left[\max\{b_{ij}+(1-2b_{ij})\eta_{ij},0\}\right]^\zeta,
\quad \eta_{ij}=\eta_{ji}\sim\mathcal N(0,\sigma^2).
$$

The recommendation tolerance $\tau_R>0$ differs from behavioral confidence radius $\epsilon$; larger $\zeta>0$ concentrates sampling on high-scoring holders. With noise, holders beyond $\tau_R$ can receive positive weight. Raw weights are recomputed every round and are symmetric before recipient-specific filtering and normalization. StructureRandom uses $w_{ij}=s_{ij}^{\zeta}$ without the ranked Structure algorithm's score noise. Paper sensitivity comparisons use $\tau_R=.4$, $\zeta\in\{1,4,16\}$ and, for OpinionRandom, $\sigma\in\{0,.1\}$.

Both exclude the recipient and followed holders, draw at most $k_R+4$ positive-weight candidates without replacement, and apply common post selection and original-author filtering in sampled order, returning at most $k_R$ posts. They may return fewer posts because candidates are absent or filtered; zero total weight returns none. With history, holder selection still uses current agent opinions or network scores before history sampling. This differs from Opinion's direct indexing of historical post values.

### 7.3 Opinion adjustment

For $m_i=|N_i|+|M_i|>0$,

$$
x_i(t+1)=(1-\alpha)x_i(t)
+\frac{\alpha}{m_i}\left[
\sum_{c\in N_i(t)}\tau(c)+\sum_{c\in M_i(t)}\tau(c)\right].
$$

If both lists are empty, the opinion stays unchanged. Every concordant occurrence has equal weight. Discordant entries do not enter the mean, and there is no repulsive update or direct opinion noise.

#### Other dynamics in the simulator

The Go dynamics interface supplies both concordance and opinion adjustment. The additional modules share the recommendation interface, synchronous commitment, content-production and follow-replacement framework; reposting and rewiring use their own concordance conditions.

| Module | Opinion and concordance | Implemented one-round update |
| --- | --- | --- |
| Deffuant | Continuous opinions; same confidence condition as HK | Uniformly draw one entry $c$ from the concatenation of $N_i$ and $M_i$ and set $x_i(t+1)=x_i(t)+\alpha[\tau(c)-x_i(t)]$. No concordant entry leaves the opinion unchanged. Only the recipient's next opinion is changed; commitment remains synchronous. |
| Voter | Boolean opinions; equality is concordance | If any followed or recommended entry is discordant, flip with probability `Influence`; otherwise remain unchanged. The implemented flip probability does not depend on the fraction of discordant entries. |
| Galam | Boolean opinions; equality is concordance | A `false` agent with at least one `true` input changes to `true` with probability `Influence`. A `true` agent remains unchanged. |

For Deffuant, `Influence` is $\alpha$ above. For the Boolean modules, it is a conditional flip probability; their default opinions are independent, equally likely Boolean values. Module names follow the code, and the table states their implemented rules. All paper experiments described here use HK. The continuous opinion scale, paper measures and HK stopping convention should be replaced as appropriate when using other dynamics.

### 7.4 Content production

If $N_i(t)\ne\varnothing$, agent $i$ reposts with probability $p$, choosing uniformly from the concatenation of $N_i(t)$ and $M_i(t)$ and preserving original author, publication round and post value. Otherwise it publishes an original post with value $x_i(t+1)$. Having concordant recommendations alone, without a concordant followed post, does not make an agent eligible to repost. Thus $p$ is a conditional branch probability, rather than the unconditional repost share among published posts.

Every agent shares one post per round, visible from the next round. Reposting eligibility uses the old opinion; original content uses the new opinion. When generating $S_{t+1}$ from $S_t$, the current Go Scenario labels a new original post with $s=t+1$. Initial posts have special label $s=-1$ and count as original initial placements. Resharing one's own older post is still a repost and does not change its original publication label.

### 7.5 Follow replacement

If $D_i^A(t)\ne\varnothing$ and $M_i(t)\ne\varnothing$, agent $i$ attempts replacement with probability $q$. It draws one discordant followed entry and one concordant recommended entry $c^\ast$, independently and uniformly within their lists. The removed target is the discordant post's holder $j$; the new target is the recommendation's original author $o(c^\ast)$.

At commitment, replace $i\to j$ with $i\to o(c^\ast)$ if the new edge does not already exist. Otherwise make no replacement and do not retry. Multiple concordant entries by the same author are separate sampling entries. Each agent replaces at most one outgoing edge per round. Successful replacement preserves its actual out-degree and the total edge count.

### 7.6 Stopping

Ordinary HK runs use an operational stopping rule based on opinion and rewiring activity. After each round, increment a stable-round counter if there were no successful rewirings and $\max_i|x_i(t+1)-x_i(t)|<10^{-7}$; otherwise reset it to zero. Stop after the configured stability condition or maximum horizon.

The historical main-scan method specifies 60 consecutive stable rounds and a 20,000-round cap. The current implementation stops when the stable counter exceeds 60, requiring 61 rounds; its ordinary CLI default maximum is 15,000 and the paper designs explicitly request 20,000. Fixed-horizon interventions use their specified horizons. Record actual endpoints and stop reasons, retaining capped runs as capped endpoints. The analysis repository's reproduction guide and paper's version comparison identify historical differences; current rules do not establish the exact generating commit of the original main scan.

## References

Grimm, V., et al. (2006). A standard protocol for describing individual-based and agent-based models. *Ecological Modelling*, 198, 115–126. [DOI](https://doi.org/10.1016/j.ecolmodel.2006.04.023).

Grimm, V., et al. (2020). The ODD Protocol for Describing Agent-Based and Other Simulation Models: A Second Update to Improve Clarity, Replication, and Structural Realism. *JASSS*, 23(2), 7. [Article](https://www.jasss.org/23/2/7.html).

Hegselmann, R., & Krause, U. (2002). Opinion dynamics and bounded confidence: Models, analysis and simulation. *JASSS*, 5(3), 2. [Article](https://www.jasss.org/5/3/2.html).

Sasahara, K., et al. (2021). Social influence and unfollowing accelerate the emergence of echo chambers. *Journal of Computational Social Science*, 4, 381–402. [DOI](https://doi.org/10.1007/s42001-020-00084-7).
