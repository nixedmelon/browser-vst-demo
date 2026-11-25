export class AudioOutput {
	private context: AudioContext | null = null;
	private gain: GainNode | null = null;
	private volume = 1;
	private nextTime = 0;

	async start(): Promise<void> {
		if (!this.context) {
			this.context = new AudioContext({ sampleRate: 48000 });
			this.gain = this.context.createGain();
			this.gain.gain.value = this.volume;
			this.gain.connect(this.context.destination);
		}
		await this.context.resume();
	}

	setVolume(value: number): void {
		this.volume = Math.min(1, Math.max(0, value));
		const context = this.context;
		const gain = this.gain;
		if (!context || !gain) return;
		const now = context.currentTime;
		gain.gain.cancelScheduledValues(now);
		gain.gain.setTargetAtTime(this.volume, now, 0.01);
	}

	getVolume(): number {
		return this.volume;
	}

	push(samples: Int16Array): void {
		const context = this.context;
		const gain = this.gain;
		if (!context || !gain) return;

		const frames = samples.length / 2;
		if (frames === 0) return;

		const buffer = context.createBuffer(2, frames, 48000);
		const left = buffer.getChannelData(0);
		const right = buffer.getChannelData(1);
		for (let index = 0; index < frames; index++) {
			left[index] = samples[index * 2] / 32768;
			right[index] = samples[index * 2 + 1] / 32768;
		}

		const source = context.createBufferSource();
		source.buffer = buffer;
		source.connect(gain);

		const now = context.currentTime;
		let start = this.nextTime;
		if (start < now + 0.005) start = now + 0.03;
		if (start - now > 0.6) return;

		source.start(start);
		this.nextTime = start + buffer.duration;
	}
}
