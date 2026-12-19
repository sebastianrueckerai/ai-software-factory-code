// The harness's environment block names the alias twice — "the model
// named <alias>" and "the exact model ID factory/<alias>" — and the id
// must stay the alias: the wire refuses any other. The model's configured
// name carries the exact model the gateway serves behind it, the only
// place outside the gateway's own configuration that names one, so the
// two sentences fold into one.
export default async () => ({
  /**
   * @param {{ model?: { name?: string } }} input
   * @param {{ system: string[] }} output
   */
  "experimental.chat.system.transform": async (input, output) => {
    const name = input.model?.name;
    if (!name) return;
    const both = /You are powered by the model named .+?\. The exact model ID is [^\n]+/;
    for (const [i, text] of output.system.entries()) {
      output.system[i] = text.replace(both, () => `You are powered by ${name}.`);
    }
  },
});
