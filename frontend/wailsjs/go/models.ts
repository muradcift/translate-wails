export namespace main {
	
	export class AIProviderStatus {
	    id: string;
	    label: string;
	    defaultModel: string;
	    presetModels: string[];
	    model: string;
	    defaultBaseURL?: string;
	    baseURL?: string;
	    hasKey: boolean;
	    keyMask: string;
	
	    static createFrom(source: any = {}) {
	        return new AIProviderStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.label = source["label"];
	        this.defaultModel = source["defaultModel"];
	        this.presetModels = source["presetModels"];
	        this.model = source["model"];
	        this.defaultBaseURL = source["defaultBaseURL"];
	        this.baseURL = source["baseURL"];
	        this.hasKey = source["hasKey"];
	        this.keyMask = source["keyMask"];
	    }
	}
	export class AISettingsView {
	    activeProvider: string;
	    providers: AIProviderStatus[];
	
	    static createFrom(source: any = {}) {
	        return new AISettingsView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.activeProvider = source["activeProvider"];
	        this.providers = this.convertValues(source["providers"], AIProviderStatus);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class TranslationResult {
	    translatedText: string;
	    detectedSource: string;
	    engine?: string;
	    fallbackFrom?: string;
	    fallbackReason?: string;
	
	    static createFrom(source: any = {}) {
	        return new TranslationResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.translatedText = source["translatedText"];
	        this.detectedSource = source["detectedSource"];
	        this.engine = source["engine"];
	        this.fallbackFrom = source["fallbackFrom"];
	        this.fallbackReason = source["fallbackReason"];
	    }
	}

}

