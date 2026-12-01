package agent

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// Resuming workers in a user turn (after 1.0.40, simplified). Phrase rules
// kept blocking real requests: "możesz je wznowić ..., nie?" read as a
// question, a model-not-found failure read as a task failure, so five resumes
// were refused while the user watched. The user is present in a user turn and
// sees what the coordinator does, so:
//
//   - in a user turn (a typed message or a button) the coordinator may resume
//     any worker the message plausibly refers to - no imperative or question
//     matching, no failure-type gate;
//   - an explicit negation about resuming stops it ("nie wznawiaj", "don't
//     resume", "zostaw je"), and workers named in a negated clause are left
//     out ("wznów je, ale nie 376");
//   - worker numbers in the message narrow it ("wznów 363");
//   - a worker the user stopped must be named;
//   - automatic and wake turns never resume (wakeResumeRefusal).

// resumeIntent is what a user message says about resuming workers.
type resumeIntent struct {
	// negated: the message says not to resume ("nie wznawiaj", "zostaw je").
	negated bool
	// general: a resume clause says "the others", "the rest" or "all"
	// ("możesz wznowić innych agentów", "resume the rest"): no restriction to
	// numbers, whatever else the message mentions.
	general bool
	// named: worker numbers the user lists for resuming ("wznów 577 i 578");
	// excluded: numbers the user leaves out ("wznów je, ale nie 376",
	// "wznów wszystkich oprócz 378").
	named, excluded map[string]bool
}

// Only numbers the user lists for resuming narrow a resume. A number
// elsewhere in the message ("578 skończył", "1.0.46", "2 minuty") names no
// worker for it: in a long conversation every small number is some worker,
// and a message that mentioned one finished worker and then said "możesz
// wznowić innych" refused all the others (user report, 1.0.46).

// generalWords in a resume clause mean every waiting worker.
var generalWords = map[string]bool{
	"innych": true, "inne": true, "innego": true, "pozostałych": true, "pozostalych": true, "pozostałe": true, "pozostale": true,
	"resztę": true, "reszte": true, "reszty": true, "reszta": true, "wszystkich": true, "wszystkie": true, "wszystko": true,
	"others": true, "other": true, "rest": true, "remaining": true, "all": true, "everyone": true, "everything": true,
	"anderen": true, "übrigen": true, "ubrigen": true, "alle": true, "restlichen": true,
	"autres": true, "tous": true, "toutes": true, "otros": true, "otras": true, "demás": true, "demas": true, "todos": true, "todas": true,
	"altri": true, "tutti": true, "outros": true, "остальных": true, "остальные": true, "других": true, "всех": true,
	"інших": true, "решту": true, "всіх": true, "ostatní": true, "ostatni": true, "všechny": true, "ostatné": true, "všetky": true,
	"andre": true, "andra": true, "övriga": true, "muut": true, "kaikki": true, "diğerlerini": true, "hepsini": true,
}

// exceptWords start a list of workers left out inside a resume clause.
var exceptWords = map[string]bool{
	"oprócz": true, "oprocz": true, "poza": true, "except": true, "excluding": true, "besides": true, "außer": true, "ausser": true,
	"sauf": true, "excepto": true, "salvo": true, "tranne": true, "кроме": true, "крім": true, "kromě": true, "okrem": true,
}

// listWords may sit between the numbers of a list clause ("379 i 380",
// "worker-8 and worker-9").
var listWords = map[string]bool{
	"i": true, "oraz": true, "a": true, "też": true, "tez": true, "and": true, "too": true, "also": true, "und": true, "et": true,
	"y": true, "e": true, "и": true, "і": true, "ve": true, "ja": true, "og": true, "och": true, "en": true, "si": true, "și": true,
	"worker": true, "workera": true, "workery": true, "workerów": true, "workerow": true, "workers": true,
	"agent": true, "agenta": true, "agenty": true, "agentów": true, "agentow": true, "agents": true,
}

// resumeWords are resume/continue verbs in the languages of the UI; a word
// also counts when it starts with one of resumeStems (inflected and clitic
// forms: "wznowić", "reanúdalos", "продолжай").
var resumeWords = map[string]bool{
	"wznów": true, "wznow": true, "wznawiaj": true, "wznówcie": true, "wznowcie": true, "kontynuuj": true, "kontynuujcie": true,
	"dokończ": true, "dokoncz": true, "dokończcie": true, "ponów": true, "ponow": true, "ponowić": true, "ponowic": true,
	"resume": true, "continue": true, "retry": true, "restart": true, "rerun": true, "unpause": true,
	"weiter": true, "weitermachen": true, "fortfahren": true, "fortsetzen": true, "setze": true,
	"continúa": true, "continua": true, "continúe": true, "continuar": true, "continuez": true, "continuer": true,
	"continuare": true, "riprendi": true, "reprends": true, "reprenez": true, "reprendre": true, "retome": true, "retomar": true,
	"pokračuj": true, "pokracuj": true, "pokračujte": true, "obnov": true, "obnovte": true, "folytasd": true, "folytatsd": true,
	"fortsæt": true, "fortsett": true, "fortsätt": true, "jatka": true, "jätka": true, "tęsk": true, "turpini": true, "devam": true,
}

var resumeStems = []string{
	"wznow", "wznów", "kontynu", "reanud", "riprend", "retom", "fortsetz", "wiederaufnehm", "hervat",
	"продолж", "возобнов", "продовж", "віднов", "възобнов", "продължи", "nastavi", "pokračuj", "folytat", "jatka", "συνέχισ",
	"sürdür", "devam", "turpin", "nadaljuj", "genoptag", "återuppt", "reia", "reluați", "continuă", "tęsk", "folytasd",
}

func isResumeWord(w string) bool {
	if resumeWords[w] {
		return true
	}
	for _, stem := range resumeStems {
		if strings.HasPrefix(w, stem) {
			return true
		}
	}
	return false
}

// workerNumbers returns the worker numbers a clause names: "worker363",
// "worker 363", "agenta 7" or a bare number.
func workerNumbers(words []string) []string {
	var out []string
	for _, w := range words {
		num := w
		for _, prefix := range []string{"workera", "workerowi", "worker", "agenta", "agent"} {
			if rest, ok := strings.CutPrefix(w, prefix); ok && rest != "" {
				num = rest
				break
			}
		}
		if num != "" && strings.IndexFunc(num, func(r rune) bool { return !unicode.IsDigit(r) }) < 0 {
			out = append(out, num)
		}
	}
	return out
}

// resumeNegators directly before a resume verb negate it ("nie wznawiaj",
// "don't resume", "never continue"); "nie?" elsewhere in the sentence does not.
var resumeNegators = map[string]bool{"nie": true, "not": true, "dont": true, "never": true, "nigdy": true, "no": true, "nicht": true, "ne": true, "не": true}

// leaveWords followed by a pronoun or "workers" mean "leave them stopped".
var leaveWords = map[string]bool{"zostaw": true, "zostawcie": true, "leave": true, "lass": true, "laisse": true, "deja": true, "лиши": true, "залиш": true, "оставь": true}

var leaveObjects = map[string]bool{"je": true, "ich": true, "go": true, "them": true, "it": true, "workery": true, "agentów": true, "agentow": true, "workerów": true, "workerow": true, "sie": true, "les": true, "los": true, "их": true}

func readResumeIntent(prompt string) resumeIntent {
	in := resumeIntent{named: map[string]bool{}, excluded: map[string]bool{}}
	// listing: the previous clause asked to resume, so a following clause of
	// bare numbers continues its list ("wznów worker-374, 379 i 380").
	listing := false
	for _, c := range splitClauses(prompt) {
		words := statusWords(c.text)
		negatedResume, negatedClause, resumeClause, pureList := false, false, false, len(words) > 0
		for i, w := range words {
			if negationWords[w] {
				negatedClause = true
			}
			if isResumeWord(w) {
				resumeClause = true
				if (i > 0 && resumeNegators[words[i-1]]) || (i > 1 && resumeNegators[words[i-2]]) {
					negatedResume = true
				}
			}
			if leaveWords[w] && i+1 < len(words) && leaveObjects[words[i+1]] {
				negatedResume = true
			}
			if !listWords[w] && len(workerNumbers([]string{w})) == 0 {
				pureList = false
			}
		}
		in.negated = in.negated || negatedResume
		if resumeClause && !negatedResume {
			for _, w := range words {
				if generalWords[w] {
					in.general = true
				}
			}
		}
		listed := resumeClause || (pureList && (listing || !negatedClause))
		except := false
		for i, w := range words {
			if exceptWords[w] {
				except = true
			}
			nums := workerNumbers([]string{w})
			if len(nums) == 0 {
				continue
			}
			// "ale nie 376": a number right after a negation is left out.
			afterNegation := i > 0 && (negationWords[words[i-1]] || listWords[words[i-1]] && i > 1 && negationWords[words[i-2]])
			switch {
			case c.question && !resumeClause:
				// "200 GB, nie?" names no worker.
			case except || (negatedClause && (afterNegation || listed)):
				in.excluded[nums[0]] = true
			case listed:
				in.named[nums[0]] = true
			}
		}
		listing = (resumeClause && !negatedResume) || (listing && pureList)
	}
	return in
}

// resumeRefusal decides a resume of a failed, stopped or interrupted worker
// in a user turn: "" allows it, otherwise a reason the coordinator relays.
// known holds this conversation's worker numbers (a bare number names one
// only when such a worker exists).
func resumeRefusal(prompt, target, status string, known map[string]bool) string {
	num := strings.TrimPrefix(target, "worker-")
	in := readResumeIntent(prompt)
	if in.negated {
		return fmt.Sprintf("refused: the user said not to resume workers now. Do not resume %s.", target)
	}
	if in.excluded[num] && known[num] {
		return fmt.Sprintf("refused: the user said not to resume %s. Do not resume it.", target)
	}
	named := map[string]bool{}
	for n := range in.named {
		if known[n] || n == num {
			named[n] = true
		}
	}
	// "wznów 577 i pozostałych", "resume the others": a general request
	// covers every waiting worker; only a plain list of numbers narrows it.
	if !in.general && len(named) > 0 && !named[num] {
		list := make([]string, 0, len(named))
		for n := range named {
			list = append(list, "worker-"+n)
		}
		sort.Strings(list)
		return fmt.Sprintf("refused: the user asked to resume only the workers they named (%s), not %s. "+
			"If the user meant the others too, ask in one short sentence.", strings.Join(list, ", "), target)
	}
	if status == "stopped" && !named[num] {
		return fmt.Sprintf("refused: %s was stopped on request, so a general resume does not include it. "+
			"Resume the others; ask the user in one short sentence whether to resume %s too.", target, target)
	}
	return ""
}
