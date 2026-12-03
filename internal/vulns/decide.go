package vulns

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/ingrest-dev/ingrest/internal/ai"
)

type VulnAISignal struct {
	Vuln   string     `json:"vuln"`
	Runs   float64    `json:"runs" doc:"Probability that the package runs in the service"`
	Attack [3]float64 `json:"attack" doc:"Probabilities of the attack preconditions: local access or off-by-default feature, credentials or user interaction, network access only"`
	Risk   float64    `json:"risk"`
}

var attackLevels = []string{
	"Local access to the host, or a feature or configuration that is off by default",
	"Valid credentials, user interaction or a rarely used feature",
	"Only network access to the service",
}

func decisionQuestions(in aiContext) map[string]ai.Question {
	qs := make(map[string]ai.Question, 2*len(in.Vulnerability))
	for i, v := range in.Vulnerability {
		n := strconv.Itoa(i)
		qs["runs_"+n] = ai.Question{
			Type: "noul",
			Instructions: fmt.Sprintf("For vulnerability `%s`: the affected package is part of the code that the running service executes while it handles requests. "+
				"It is false for build tools, development dependencies, command-line utilities that merely ship inside the image, and libraries the service never calls.", v.ID),
		}
		qs["attack_"+n] = ai.Question{
			Type:         "score",
			Instructions: fmt.Sprintf("For vulnerability `%s`: what does an attacker need to exploit it against this service?", v.ID),
			Criteria:     attackLevels,
		}
	}
	return qs
}

func decisionState(in aiContext) map[string]any {
	st := map[string]any{"subject": in.Subject, "reachable_from_internet": in.Internet, "vulnerabilities": in.Vulnerability}
	if in.Name != "" {
		st["name"] = in.Name
	}
	return st
}

func (s *Service) askDecision(ctx context.Context, cfg ai.Config, in aiContext) (string, []VulnAISignal, error) {
	model, answers, err := s.d.AI.Decide(ctx, cfg, decisionState(in), decisionQuestions(in))
	if err != nil {
		return model, nil, err
	}
	signals := make([]VulnAISignal, 0, len(in.Vulnerability))
	for i, v := range in.Vulnerability {
		n := strconv.Itoa(i)
		runs, attack := answers["runs_"+n], answers["attack_"+n]
		if runs.Noul == nil || attack.Probabilities == nil {
			return model, nil, fmt.Errorf("no answer for %s", v.ID)
		}
		sg := VulnAISignal{Vuln: v.ID, Runs: clamp01(*runs.Noul)}
		for l := range sg.Attack {
			sg.Attack[l] = clamp01(attack.Probabilities[strconv.Itoa(l)])
		}
		sg.Risk = sg.Runs * (sg.Attack[2] + sg.Attack[1]/2)
		signals = append(signals, sg)
	}
	return model, signals, nil
}

func decisionVerdict(v *VulnAIVerdict, in aiContext, signals []VulnAISignal) error {
	if len(signals) == 0 {
		return errors.New("no vulnerabilities to assess")
	}
	risk := 0.0
	for _, sg := range signals {
		risk = max(risk, sg.Risk)
	}
	v.Signals = signals
	act := in.PolicyAction
	if act == "" || len(in.Allowed) == 1 {
		act = in.Allowed[0]
	}
	if risk < 0.5 {
		v.Action, v.Confidence = ActionNotify, 1-risk
	} else {
		v.Action, v.Confidence = act, risk
	}
	return nil
}

func clamp01(f float64) float64 {
	return min(max(f, 0), 1)
}
