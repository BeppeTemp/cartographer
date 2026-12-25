package search

import (
	"slices"
	"strings"
)

// The function words of each language a KB can declare (settings.yaml
// `language`), stored as Fold leaves them ("für" is "fur") and without
// duplicates. Function words only: a content word here would be unfindable by
// the any-term pass of every KB of that language.
var stopwordLists = map[string]string{
	"en": `a an the and or but if so of to in on at by for from with without about
		into over under between through after before is are was were be been being
		am do does did doing have has had i you he she it we they me him her us
		them my your his its our their this that these those what which who whom
		whose when where why how not no nor can could will would shall should may
		might must there here as than then too also any some s t d m ll re ve don
		doesn didn isn aren wasn weren won wouldn couldn shouldn hasn haven hadn
		ain`,
	"it": `il lo la i gli le l un uno una di a da in con su per tra fra del dello
		della dei degli delle al allo alla ai agli alle dal dalla dai dalle nel
		nello nella nei nelle sul sulla sui sulle
		dell all dall nell sull dallo dagli sullo sugli c d e ed o ma se che chi cui non
		come dove quando quale quali quanto perche piu io tu lui lei noi voi loro
		mi ti si ci vi ne questo questa questi queste quello quella sono sei siamo
		siete era erano essere ho hai ha abbiamo hanno avere fare faccio fa fanno
		posso puo devo deve anche cos dov com quant quest quell n anch`,
	"es": `el la los las un una unos unas de del al a en con sin por para sobre
		entre desde hasta y o u pero si que quien cual cuales como cuando donde
		cuanto porque no ni yo tu usted nosotros ellos ellas me te se nos le les
		lo su sus mi mis este esta estos estas ese esa eso es son soy somos era
		eran ser estar estan he ha han hay haber hacer hace hago puedo puede debo
		debe tambien mas muy`,
	"fr": `le la les l un une des du de d a au aux en dans sur sous par pour avec
		sans entre chez et ou mais si que qui quoi quel quelle quels quelles dont
		comment quand pourquoi combien ne pas plus je tu il elle nous vous ils
		elles on me te se lui leur ce cet cette ces son sa ses mon ma mes est sont
		suis sommes etait etre ai as ont avons avoir faire fait fais peux peut
		dois doit aussi qu j n s c m t`,
	"de": `der die das den dem des ein eine einen einem einer eines und oder aber
		wenn dass von zu zum zur in im an am auf aus bei mit nach uber unter fur
		vor durch ohne um ist sind war waren sein bin bist seid habe hast hat
		haben hatte werden wird wurde kann konnen muss mussen soll sollen ich du
		er sie es wir ihr mich mir uns dieser diese dieses was wer wie wo wann
		warum welche welcher welches nicht kein keine auch als`,
	"pt": `o a os as um uma uns umas de do da dos das em no na nos nas ao aos por
		pelo pela para com sem sobre entre ate desde e ou mas se que quem qual
		quais como quando onde quanto porque nao nem eu tu voce ele ela eles elas
		me te lhe seu sua seus suas meu minha este esta estes estas esse essa isso
		sao sou somos era eram ser estar estao foi ha ter tem temos tenho fazer
		faz faco posso pode devo deve tambem mais muito`,
}

// stopwords is stopwordLists as sets, built once.
var stopwords = func() map[string]map[string]bool {
	sets := make(map[string]map[string]bool, len(stopwordLists))
	for lang, list := range stopwordLists {
		set := map[string]bool{}
		for _, w := range strings.Fields(list) {
			set[w] = true
		}
		sets[lang] = set
	}
	return sets
}()

// OrTerms returns the terms the any-term (OR) pass searches for a KB written in
// lang: terms, in order and as spelled, without the stopwords of English and of
// lang. "" or an unknown code is English alone. Both backends call it on the
// terms they tokenize themselves.
//
// Traps:
//   - The lists are stored folded and SQLite's terms keep case, diacritics and
//     inner punctuation, so the lookup is on the folded pieces Tokenize makes of
//     a term: "what's" is dropped (what, s), "gateway's" is kept.
//   - SQLite's trigram tokenizer matches substrings: "the" also matches "other"
//     and "then", so a stopword there widens the pass far more than in memory.
//   - When every term is a stopword they are all returned: the caller asked for
//     exactly those words. SQLite drops terms under three characters first, so
//     "what is the rg" is all stopwords there and not in memory.
//   - The AND pass is exempt: a title made of stopwords still matches it.
//   - The language is an argument of the call, never state of a shared index:
//     the setting changes while an index lives.
func OrTerms(terms []string, lang string) []string {
	var kept []string
	for _, t := range terms {
		content := func(w string) bool { return !stopwords["en"][w] && !stopwords[lang][w] }
		if slices.ContainsFunc(Tokenize(t), content) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		return terms
	}
	return kept
}
