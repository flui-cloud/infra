package contract

// ModelsRule says that the provider answers questions to AI models, as OpenAI
// does, and how a person connects a key made only for that. It is for services
// paid by use: one with a fee or reserved capacity is not declared.
type ModelsRule struct {
	// Name is how the provider calls it.
	Name string `json:"name"`
	// Endpoint is the address the paths of OpenAI are added to.
	Endpoint string `json:"endpoint"`
	// AnswersFrom is where the provider says requests are processed.
	AnswersFrom string `json:"answersFrom"`
	// Pricing is the page with the price of each model.
	Pricing string `json:"pricing"`
	// Connection asks for one secret, the key.
	Connection ConnectionForm `json:"connection"`
}
