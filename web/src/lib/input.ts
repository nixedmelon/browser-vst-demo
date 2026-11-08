const namedKeysyms: Record<string, number> = {
	Backspace: 0xff08,
	Tab: 0xff09,
	Enter: 0xff0d,
	Escape: 0xff1b,
	Delete: 0xffff,
	Home: 0xff50,
	End: 0xff57,
	PageUp: 0xff55,
	PageDown: 0xff56,
	ArrowLeft: 0xff51,
	ArrowUp: 0xff52,
	ArrowRight: 0xff53,
	ArrowDown: 0xff54,
	Shift: 0xffe1,
	Control: 0xffe3,
	Alt: 0xffe9,
	Meta: 0xffeb
};

export function keysymForKey(key: string): number | null {
	if (key.length === 1) return key.charCodeAt(0);
	if (key in namedKeysyms) return namedKeysyms[key];

	const functionKey = /^F(\d{1,2})$/.exec(key);
	if (functionKey) {
		const number = Number(functionKey[1]);
		if (number >= 1 && number <= 12) return 0xffbe + number - 1;
	}
	return null;
}
