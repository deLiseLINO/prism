import { EXPERIMENTAL_FLAGS, useExperimentalFlags } from '../experimental'
import { PageHeader, Section } from '../components/Patterns'

export function ExperimentalView(): JSX.Element {
  const { flags, loaded, saving, setFlag } = useExperimentalFlags()

  return (
    <section className="screen" aria-labelledby="h-experimental">
      <PageHeader id="h-experimental" icon="#i-flask" title="Experimental" />
      <Section title="Features">
        <div className="st-card">
          {EXPERIMENTAL_FLAGS.map(({ flag, label }) => (
            <label key={flag} className="experimental-flag">
              <input
                type="checkbox"
                checked={flags[flag]}
                disabled={!loaded || saving}
                onChange={(event) => setFlag(flag, event.target.checked)}
              />
              <span className="toggle__track" aria-hidden="true">
                <span className="toggle__thumb" />
              </span>
              <span className="experimental-flag__text">
                <span className="card__title">{label}</span>
              </span>
            </label>
          ))}
        </div>
      </Section>
    </section>
  )
}
